package nixexecutor

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/safefs"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/state"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
	"golang.org/x/sys/unix"
)

func newTestExecutor(t *testing.T) *Executor {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := safefs.Private(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenExecutor(root.Path)
	if err != nil {
		root.Close()
		t.Fatal(err)
	}
	// A missing cgroup parent stops admitted sessions before opening a real socket.
	e := &Executor{root: root, db: db, groups: filepath.Join(dir, "groups"), sessions: map[string]*runtimeSession{}}
	t.Cleanup(e.Close)
	return e
}

func TestSessionDiskAdmission(t *testing.T) {
	const blocks = (40 << 30) / 4096
	for _, tc := range []struct {
		name       string
		store      bool
		available  uint64
		blockSize  int64
		probeError error
		admit      bool
	}{
		{"state below floor", false, blocks - 1, 4096, nil, false},
		{"store below floor", true, blocks - 1, 4096, nil, false},
		{"state missing", false, 0, 0, unix.ENOENT, false},
		{"store missing on injected probe", true, 0, 0, unix.ENOENT, false},
		{"store statfs error", true, blocks, 4096, unix.EIO, false},
		{"invalid block size", false, blocks, -1, nil, false},
		{"at floor", false, blocks, 4096, nil, true},
		{"above floor", true, blocks + 1, 4096, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestExecutor(t)
			target := e.root.Path
			if tc.store {
				target = "/nix/store"
			}
			e.statfs = func(path string, st *unix.Statfs_t) error {
				st.Bsize, st.Bavail, st.Bfree = 4096, blocks, blocks+1
				if path == target {
					st.Bsize, st.Bavail = tc.blockSize, tc.available
					return tc.probeError
				}
				return nil
			}
			deadline := time.Now().Add(time.Hour)
			_, err := e.Call("create", Request{WorkerInstance: wire.ID(), TaskID: wire.ID(), Deadline: &deadline})
			var rows int
			if dbErr := e.db.QueryRow("SELECT count(*) FROM executor_sessions").Scan(&rows); dbErr != nil {
				t.Fatal(dbErr)
			}
			if tc.admit {
				if wire.Safe(err).Code != "executor_setup" || rows != 1 {
					t.Fatalf("did not reach session setup: rows=%d, err=%v", rows, err)
				}
				return
			}
			if wire.Safe(err).Code != "storage_pressure" || rows != 0 || len(e.sessions) != 0 {
				t.Fatalf("expected rejection without a receipt: rows=%d, sessions=%d, err=%v", rows, len(e.sessions), err)
			}
			if _, err := e.root.Stat("builds"); !os.IsNotExist(err) {
				t.Fatal("unexpected session directory", err)
			}
		})
	}
}

func TestSessionControlUnderDiskPressure(t *testing.T) {
	e := newTestExecutor(t)
	e.diskPaths = []string{"fixture"}
	e.statfs = func(path string, st *unix.Statfs_t) error {
		if path != "fixture" {
			t.Fatal("unexpected disk path", path)
		}
		st.Bsize, st.Bavail = 4096, 1
		return nil
	}
	now := time.Now().UTC()
	deadline := now.Add(time.Hour)
	a := Request{WorkerInstance: wire.ID(), TaskID: wire.ID(), Deadline: &deadline, Reason: "cancelled"}
	if _, err := e.Call("create", a); wire.Safe(err).Code != "storage_pressure" {
		t.Fatal("session admission", err)
	}
	if v, err := e.Call("describe", Request{}); err != nil || !v.(Description).Ready {
		t.Fatal("describe", v, err)
	}
	sealed, err := e.Call("stop", a)
	if err != nil || sealed.(Session).Resources.Confirmation != "never_admitted" {
		t.Fatal("stop did not seal unknown task", sealed, err)
	}
	if v, err := e.Call("create", a); err != nil || v.(Session).ID != sealed.(Session).ID {
		t.Fatal("delayed create did not return the stop receipt", v, err)
	}
	a.SessionID = sealed.(Session).ID
	for _, method := range []string{"status", "stop", "evidence_list", "evidence_release"} {
		if _, err := e.Call(method, a); err != nil {
			t.Fatal(method, err)
		}
	}

	s := &Session{ID: wire.ID(), WorkerInstance: a.WorkerInstance, TaskID: wire.ID(), Created: now, Deadline: now.Add(time.Minute), Resources: wire.NixResources{State: "owned"}}
	if err := e.save(s); err != nil {
		t.Fatal(err)
	}
	a.TaskID, a.SessionID = s.TaskID, s.ID
	if v, err := e.Call("extend", a); err != nil || !v.(Session).Deadline.Equal(deadline) {
		t.Fatal("extend", v, err)
	}
	a.TaskID, a.SessionID = wire.ID(), ""
	if _, err := e.Call("create", a); wire.Safe(err).Code != "resource_busy" {
		t.Fatal("active session must take precedence", err)
	}
}

func TestSealedSessionInventorySurvivesRestartAndReleasesOwnedFiles(t *testing.T) {
	e := newTestExecutor(t)
	// A full filesystem must not gate the inventory or removal of retained evidence.
	e.statfs = func(_ string, st *unix.Statfs_t) error {
		st.Bsize, st.Bavail = 4096, 0
		return nil
	}
	root := e.root
	s := &Session{ID: wire.ID(), WorkerInstance: wire.ID(), TaskID: wire.ID(), ExecutorInstance: e.db.InstanceID, Resources: wire.NixResources{State: "owned"}}
	if err := e.save(s); err != nil {
		t.Fatal(err)
	}
	a := Request{SessionID: s.ID, WorkerInstance: s.WorkerInstance, TaskID: s.TaskID}
	base := path.Join("builds", s.ID, "nix-build-test.drv-0.chroot", "build", "vm-test-evidence")
	if err := root.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 205 {
		if err := os.WriteFile(filepath.Join(root.Path, base, fmt.Sprintf("node-%03d.log", i)), []byte("retained result"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sibling := filepath.Join(root.Path, "unrelated")
	if err := os.WriteFile(sibling, []byte("different session"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { return os.Symlink(sibling, filepath.Join(root.Path, base, "outside-link")) },
		func() error { return os.Link(sibling, filepath.Join(root.Path, base, "outside-hardlink")) },
		func() error { return unix.Mkfifo(filepath.Join(root.Path, base, "pipe"), 0600) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Call("evidence_list", a); wire.Safe(err).Code != "resources_active" {
		t.Fatal("unsealed inventory", err)
	}
	s.Resources.State = "released"
	if err := e.save(s); err != nil {
		t.Fatal(err)
	}
	e.sessions = map[string]*runtimeSession{}
	v, err := e.Call("evidence_list", a)
	if err != nil {
		t.Fatal(err)
	}
	first := v.(ArtifactPage)
	if len(first.Files) != 200 || first.NextCursor != 200 {
		t.Fatal("first inventory page", first)
	}
	// Reconstruct the executor as after a process restart, including its ledger
	// lookup. Object references remain bound to the original session.
	e.sessions = map[string]*runtimeSession{}
	a.Cursor = first.NextCursor
	v, err = e.Call("evidence_list", a)
	if err != nil {
		t.Fatal(err)
	}
	last := v.(ArtifactPage)
	if len(last.Files) != 5 || last.NextCursor != 0 {
		t.Fatal("last inventory page", last)
	}
	a.ArtifactID = first.Files[0].ID
	file, size, err := e.openArtifact(a)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(data) != "retained result" || size != int64(len(data)) {
		t.Fatal("retained bytes", string(data), size, err)
	}
	other := a
	other.TaskID = wire.ID()
	if _, _, err = e.openArtifact(other); wire.Safe(err).Code != "ownership_mismatch" {
		t.Fatal("cross-task reference", err)
	}
	other = a
	other.ArtifactID = "../unrelated"
	if _, _, err = e.openArtifact(other); err == nil {
		t.Fatal("path accepted as an object identity")
	}
	if _, err = e.Call("evidence_release", a); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Call("evidence_release", a); err != nil {
		t.Fatal("release retry", err)
	}
	if _, err = root.Stat(path.Join("builds", s.ID)); !os.IsNotExist(err) {
		t.Fatal("build directory retained", err)
	}
	if data, err = os.ReadFile(sibling); err != nil || string(data) != "different session" {
		t.Fatal("sibling changed", err)
	}
	if _, _, err = e.openArtifact(a); wire.Safe(err).Code != "evidence_released" {
		t.Fatal("released object readable", err)
	}
}

func TestInventorySkipsFailedDependencyBuildTreesAndCachesUsage(t *testing.T) {
	e := newTestExecutor(t)
	root := e.root

	s := &Session{ID: wire.ID(), WorkerInstance: wire.ID(), TaskID: wire.ID(), ExecutorInstance: e.db.InstanceID, Resources: wire.NixResources{State: "released"}}
	if err := e.save(s); err != nil {
		t.Fatal(err)
	}
	// Populate >200,000 entries inside non-evidence dependency build subtrees would
	// hit the traversal ceiling without directory pruning; create 1,000 nested dirs
	// and verify only vm-test-evidence files are indexed while unrelated subtrees skip.
	depTree := filepath.Join(root.Path, "builds", s.ID, "nix-build-dep.drv-0.chroot", "build", "source")
	if err := os.MkdirAll(depTree, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		if err := os.WriteFile(filepath.Join(depTree, fmt.Sprintf("src-%04d.c", i)), []byte("int x;"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	directEvidence := filepath.Join(root.Path, "builds", s.ID, "nix-build-direct.drv-0", "vm-test-evidence")
	if err := os.MkdirAll(directEvidence, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directEvidence, "driver-result.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}

	req := Request{SessionID: s.ID, WorkerInstance: s.WorkerInstance, TaskID: s.TaskID}
	v, err := e.Call("evidence_list", req)
	if err != nil {
		t.Fatal(err)
	}
	page := v.(ArtifactPage)
	if len(page.Files) != 1 || page.Files[0].Name != "driver-result.json" {
		t.Fatalf("unexpected pruned inventory: %+v", page)
	}

	descAny, err := e.Call("describe", Request{})
	if err != nil {
		t.Fatal(err)
	}
	desc := descAny.(Description)
	if desc.EvidenceError != nil || desc.EvidenceBytes <= 0 || desc.EvidenceObserved == nil {
		t.Fatalf("unexpected executor description: %+v", desc)
	}
}

func TestRecoveryPropagatesBlockedSessionWriteFailure(t *testing.T) {
	db, err := state.OpenExecutor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Executor{db: db, sessions: map[string]*runtimeSession{}}
	s := &Session{ID: wire.ID(), WorkerInstance: wire.ID(), TaskID: wire.ID(), ExecutorInstance: wire.ID(), Resources: wire.NixResources{State: "owned"}}
	if err := e.save(s); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TRIGGER deny_recovery BEFORE UPDATE ON executor_sessions BEGIN SELECT RAISE(ABORT,'recovery write'); END"); err != nil {
		t.Fatal(err)
	}
	if err := e.recover(); err == nil {
		t.Fatal("recovery accepted an unpersisted session")
	}
}
