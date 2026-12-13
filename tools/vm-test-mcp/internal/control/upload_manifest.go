package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

var sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// The upload lock serializes the manifest with object publication. HTTP retries
// reassert immutable content; no business operation is needed to close an upload.
func (s *Server) uploadManifest(w http.ResponseWriter, r *http.Request, t *Transfer, right string) {
	if r.Method != "PUT" {
		s.serveFile(w, r, path.Join("transfers", t.ID, "manifest.json"))
		return
	}
	if right != "write" {
		httpError(w, 403, wire.Fail("forbidden", "Upload capability is read-only"))
		return
	}
	data, err := io.ReadAll(io.LimitReader(uploadReader{r.Context(), r.Body}, wire.MaxManifestBytes+1))
	var m wire.UploadManifest
	if err == nil {
		err = wire.DecodeLimit(data, &m, wire.MaxManifestBytes)
	}
	if err != nil {
		httpError(w, 400, err)
		return
	}
	if m.UploadID != t.ID || len(m.Objects) < 1 || len(m.Objects) > 100000 {
		httpError(w, 400, wire.Fail("invalid_manifest", "Expected this upload ID and 1..100000 objects"))
		return
	}
	if t.Kind == "file" && (len(m.Objects) != 1 || m.Objects[0].Name != "blob" || m.Derivation != "" || m.System != "") {
		httpError(w, 400, wire.Fail("invalid_manifest", "File input requires one blob object"))
		return
	}
	if t.Kind == "cache" {
		switch {
		case !wire.IDPattern.MatchString(m.RunID):
			httpError(w, 400, wire.Fail("invalid_manifest", "Nix cache manifest requires a valid 32-hex test_run_id"))
			return
		case !wire.StorePattern.MatchString(m.Derivation) || !strings.HasSuffix(m.Derivation, ".drv"):
			httpError(w, 400, wire.Fail("invalid_manifest", "Nix cache manifest requires a store .drv derivation path"))
			return
		case !oneOf(m.System, "x86_64-linux", "aarch64-linux"):
			httpError(w, 400, wire.Fail("invalid_manifest", "Nix cache manifest requires system x86_64-linux or aarch64-linux"))
			return
		}
	}
	slices.SortFunc(m.Objects, func(a, b wire.UploadObject) int { return strings.Compare(a.Name, b.Name) })
	var total int64
	previous := ""
	for _, o := range m.Objects {
		if !objectName(t.Kind, o.Name) || o.Name == previous || !sha256Pattern.MatchString(o.SHA256) || o.Size < 0 || o.Size > s.cfg.Storage.MaxUploadBytes-total {
			httpError(w, 400, wire.Fail("invalid_manifest", "Invalid object identity, checksum or byte budget"))
			return
		}
		previous = o.Name
		total += o.Size
	}
	if t.Kind == "cache" {
		drvInfo := strings.SplitN(path.Base(m.Derivation), "-", 2)[0] + ".narinfo"
		if !slices.ContainsFunc(m.Objects, func(o wire.UploadObject) bool { return o.Name == drvInfo }) || !slices.ContainsFunc(m.Objects, func(o wire.UploadObject) bool { return o.Name == "nix-cache-info" }) {
			httpError(w, 400, wire.Fail("invalid_manifest", "Nix manifest must contain its derivation and cache description"))
			return
		}
	}
	canonical := wire.JSON(m)
	hash := sha256.Sum256(canonical)
	digest := hex.EncodeToString(hash[:])
	s.mu.Lock()
	if t.ManifestDigest != "" {
		same := t.ManifestDigest == digest
		s.mu.Unlock()
		if !same {
			httpError(w, 409, wire.Fail("manifest_conflict", "Upload manifest is immutable"))
			return
		}
		if err = s.checkUploadLocked(t); err != nil {
			httpError(w, 409, err)
			return
		}
		w.WriteHeader(200)
		return
	}
	err = s.uploadAllowed(t)
	s.mu.Unlock()
	if err != nil {
		httpError(w, 409, err)
		return
	}
	_, _, err = s.root.Write(path.Join("transfers", t.ID, "manifest.json"), strings.NewReader(string(canonical)), wire.MaxManifestBytes)
	s.mu.Lock()
	if err == nil {
		err = r.Context().Err()
	}
	if err == nil {
		err = s.uploadAllowed(t)
	}
	if err == nil {
		err = s.reserveInputSpace(r.Context(), m.Objects)
	}
	if err == nil {
		declared := *t
		declared.ManifestDigest = digest
		declared.Derivation = m.Derivation
		declared.RunID = m.RunID
		declared.System = m.System
		declared.Updated = time.Now().UTC()
		declared.ReservedBytes = total
		err = s.db.DeclareUpload(r.Context(), &declared, m.Objects)
		if err == nil {
			*t = declared
			err = s.reuseInputObjects(r.Context(), t)
		}
	}
	s.mu.Unlock()
	if err == nil {
		err = s.checkUploadLocked(t)
	}
	if err != nil {
		httpError(w, 409, err)
		return
	}
	w.WriteHeader(200)
}

func (s *Server) deleteUpload(id string) (any, error) {
	s.mu.Lock()
	t, err := s.transfer(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if t.TaskID != "" {
		retention := s.retention(t)
		details := map[string]any{"upload_id": id, "execution_id": t.TaskID, "retention": retention}
		s.mu.Unlock()
		return nil, &wire.Error{Code: "protected", Category: "precondition", Retry: "after_change", Message: "Bound input follows its execution lifecycle", NextAction: retention.NextAction, Details: details}
	}
	t.State = "deleting"
	s.persist(t)
	var done <-chan struct{}
	if u := s.uploading[id]; u != nil {
		u.cancel()
		done = u.done
	}
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	}
	release, err := s.transferLocks.acquire(s.ctx, id, 1)
	if err != nil {
		return nil, err
	}
	defer release()
	if err = s.root.RemoveAll(path.Join("transfers", id)); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err = s.db.ExecContext(context.Background(), "DELETE FROM transfers WHERE id=?", id); err != nil {
		return nil, err
	}
	delete(s.transfers, id)
	return map[string]any{"upload_id": id, "deleted": true}, nil
}
