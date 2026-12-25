package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/nixexecutor"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func TestImportEvidenceRedactsCapabilityAcrossWriteBoundaries(t *testing.T) {
	secret := "http://executor.invalid/files/scoped-capability.signature"
	input := "copying from '" + secret + "'...\n" + secret + " complete\n"
	want := strings.ReplaceAll(input, secret, "[redacted cache]")
	for split := 0; split <= len(input); split++ {
		var out strings.Builder
		log := &importLog{w: &out, secret: secret}
		for _, part := range []string{input[:split], input[split:]} {
			if n, err := log.Write([]byte(part)); err != nil || n != len(part) {
				t.Fatal(split, n, err)
			}
		}
		if err := log.Flush(); err != nil || out.String() != want {
			t.Fatal(split, out.String(), err)
		}
	}
	var out strings.Builder
	log := &importLog{w: &out, secret: secret}
	log.Write([]byte(secret[:len(secret)-1]))
	log.Flush()
	if out.String() != "[redacted cache]" {
		t.Fatal("interrupted output exposed credential prefix", out.String())
	}
}

func TestHandoffIntegrityAndRecovery(t *testing.T) {
	w, cfg := fixture(t, os.Getuid())
	id := wire.ID()
	if err := w.root.MkdirAll(id, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.root.Path, id, "task.log"), []byte("immutable output"), 0600); err != nil {
		t.Fatal(err)
	}
	j := &Job{Started: time.Now().UTC(), Request: Request{TaskID: id}, State: "succeeded", Cleanup: "complete", Execution: &wire.NixExecution{Resources: wire.NixResources{State: "released"}, Evidence: wire.NixEvidence{State: "transferring"}}, Files: []File{{ID: wire.ID(), Name: "task.log", Root: filepath.Join(w.root.Path, id), Relative: "task.log", Size: 16}}}
	if err := w.indexFiles(j); err != nil {
		t.Fatal(err)
	}
	w.jobs[id] = j
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Call("handoff", Request{InstanceID: w.db.InstanceID, TaskID: id, ManifestDigest: "incorrect"}); wire.Safe(err).Code != "evidence_integrity" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(w.root.Path, id, "task.log")); err != nil {
		t.Fatal("mismatch lost evidence", err)
	}
	digest := wire.ManifestDigest([]wire.HandoffFile{{ID: j.Files[0].ID, Size: j.Files[0].Size, SHA256: j.Files[0].SHA256}})
	// Recreate a crash after acknowledgement persistence and before file deletion.
	j.HandoffComplete = true
	j.ManifestDigest = digest
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	w.Close()
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err = w.Call("handoff", Request{InstanceID: w.db.InstanceID, TaskID: id, ManifestDigest: digest}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(w.root.Path, id)); !os.IsNotExist(err) {
		t.Fatal("worker copies remain", err)
	}
	var n int
	w.db.QueryRow("SELECT count(*) FROM worker_files WHERE task_id=?", id).Scan(&n)
	if n != 0 {
		t.Fatal("worker file index remains")
	}
	if _, err = w.Call("handoff", Request{InstanceID: w.db.InstanceID, TaskID: id, ManifestDigest: digest}); err != nil {
		t.Fatal("handoff retry failed", err)
	}
	w.lastRetention = time.Time{}
	if err = w.expireCompleted(time.Now().Add(31 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	w.db.QueryRowContext(context.Background(), "SELECT count(*) FROM worker_jobs").Scan(&n)
	if n != 0 {
		t.Fatal("worker summary retained")
	}

}

func TestWorkerRetentionProtectsUnfinishedHandoff(t *testing.T) {
	w, _ := fixture(t, os.Getuid())
	defer w.Close()
	now := time.Now().UTC()
	old := now.Add(-31 * 24 * time.Hour)
	orphan := wire.ID()
	for _, id := range []string{orphan, "administrator-directory"} {
		if err := w.root.MkdirAll(id, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(w.root.Path, id), old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, released := range []bool{false, true} {
		j := &Job{Request: Request{TaskID: wire.ID()}, Started: old, State: "succeeded", Cleanup: "complete", HandoffComplete: true, CopiesReleased: released, HandoffFinished: &old}
		if err := w.save(j); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.expireCompleted(now); err != nil {
		t.Fatal(err)
	}
	var count int
	w.db.QueryRow("SELECT count(*) FROM worker_jobs").Scan(&count)
	if count != 1 {
		t.Fatal("worker TTL did not preserve unfinished handoff", count)
	}
	var released bool
	w.db.QueryRow("SELECT copies_released FROM worker_jobs").Scan(&released)
	if released {
		t.Fatal("wrong worker record retained")
	}
	if _, err := os.Stat(filepath.Join(w.root.Path, orphan)); !os.IsNotExist(err) {
		t.Fatal("unindexed worker directory remained", err)
	}
	if _, err := os.Stat(filepath.Join(w.root.Path, "administrator-directory")); err != nil {
		t.Fatal("unowned directory was removed", err)
	}
}

func TestPurgeReleasesBlockedEvidenceAndExecutorCopies(t *testing.T) {
	w, _ := fixture(t, os.Getuid())
	defer w.Close()
	id := wire.ID()
	if err := w.root.MkdirAll(id, 0700); err != nil {
		t.Fatal(err)
	}
	req := Request{InstanceID: w.db.InstanceID, TaskID: id}
	j := &Job{Request: req, State: "failed", Cleanup: "required", Execution: &wire.NixExecution{Resources: wire.NixResources{State: "blocked"}, Evidence: wire.NixEvidence{State: "blocked"}}}
	j.Session.Executor = &nixexecutor.Session{ID: wire.ID()}
	w.mu.Lock()
	w.jobs[id] = j
	w.mu.Unlock()
	if _, err := w.Call("purge", req); err == nil || wire.Safe(err).Code != "cleanup_required" {
		t.Fatal(err)
	}
	w.mu.Lock()
	j.Cleanup, j.Execution.Resources.State = "complete", "released"
	w.streams[id] = 1
	w.mu.Unlock()
	if _, err := w.Call("purge", req); err == nil || wire.Safe(err).Code != "resource_busy" {
		t.Fatal(err)
	}
	w.mu.Lock()
	delete(w.streams, id)
	w.mu.Unlock()
	for range 2 {
		if _, err := w.Call("purge", req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.root.Lstat(id); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	stored, err := w.loadJob(id)
	if err != nil || !stored.CopiesReleased || !w.executor.(*executorFixture).sessions[id].ArtifactsReleased {
		t.Fatal(stored, err)
	}
}
