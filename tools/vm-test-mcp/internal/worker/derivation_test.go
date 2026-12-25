package worker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/nixexecutor"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func testGraph() (Request, map[string]any, string) {
	a := Request{TaskID: wire.ID(), RunID: wire.ID(), System: "x86_64-linux", Derivation: "/nix/store/" + strings.Repeat("0", 32) + "-vm.drv"}
	attrs := map[string]any{"vmTestRunID": a.RunID, "vmTestAdapterVersion": "1", "allowSubstitutes": false, "requiredSystemFeatures": []string{"kvm"}}
	root := map[string]any{"system": a.System, "env": map[string]string{"__json": string(wire.JSON(attrs))}}
	return a, root, strings.Repeat("1", 32) + "-source.drv"
}

func TestRecursiveDerivationPolicy(t *testing.T) {
	a, root, dep := testGraph()
	graph := map[string]any{filepath.Base(a.Derivation): root}
	check := func() ([]string, error) {
		return derivationPolicy(wire.JSON(map[string]any{"version": 4, "derivations": graph}), a)
	}
	for _, key := range []string{"__noChroot", "__sandboxProfile", "impureHostDeps", "__impureHostDeps", "__impure"} {
		attrs := map[string]string{key: "1"}
		for _, d := range []any{
			map[string]any{"env": attrs},
			map[string]any{"structuredAttrs": attrs},
			map[string]any{"env": map[string]string{"__json": string(wire.JSON(attrs))}},
		} {
			graph[dep] = d
			if _, err := check(); err == nil || wire.Safe(err).Code != "policy_denied" {
				t.Fatal(key, d, err)
			}
		}
	}
	for _, d := range []any{
		map[string]any{"env": map[string]string{"outputHash": "hash"}},
		map[string]any{"structuredAttrs": map[string]string{"outputHashAlgo": ""}},
		map[string]any{"env": map[string]string{"__json": `{"outputHash":"hash"}`}},
		map[string]any{"outputs": map[string]any{"out": map[string]string{"hash": "sha256-hash"}}},
	} {
		graph[dep] = d
		if fixed, err := check(); err != nil || !slices.Equal(fixed, []string{"/nix/store/" + dep}) {
			t.Fatal(d, fixed, err)
		}
	}
	root["outputs"] = map[string]any{"out": map[string]string{"hash": "sha256-hash"}}
	if _, err := check(); err == nil || wire.Safe(err).Code != "policy_denied" {
		t.Fatal("fixed-output test root accepted", err)
	}
}

func TestFixedOutputsRequireSessionStoreOrTrustedSubstitution(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"cached", "substituted", "unavailable", "still_missing"} {
		t.Run(scenario, func(t *testing.T) {
			w, _ := fixture(t, os.Getuid())
			defer w.Close()
			a, root, dep := testGraph()
			j := &Job{Request: a, Execution: &wire.NixExecution{}, Session: Session{Executor: &nixexecutor.Session{Store: "unix:///session"}}}
			graph := map[string]any{filepath.Base(a.Derivation): root, dep: map[string]any{"env": map[string]string{"outputHash": "hash"}}}
			if scenario == "cached" {
				root["args"] = []string{strings.Repeat("x", 5<<20)}
			}
			dir := w.root.Path
			if err := os.WriteFile(filepath.Join(dir, "graph"), wire.JSON(map[string]any{"version": 4, "derivations": graph}), 0600); err != nil {
				t.Fatal(err)
			}
			w.cfg.Nix = filepath.Join(dir, "nix")
			script := fmt.Sprintf(`#!%s
set -eu
cd '%s'
scenario=%s
missing=/nix/store/22222222222222222222222222222222-source
case "$1" in
  derivation)
    test "$*" = 'derivation show --recursive --store unix:///session %s'
    exec '%s' graph ;;
  build)
    test "$#" -eq 9 && test "$4" = "--builders" && test -z "$5" || exit 3
    test "$*" = "build --store unix:///session --builders  --max-jobs 0 --no-link $missing"
    : > substitution
    test "$scenario" != unavailable ;;
  --store)
    test "$2" = unix:///session
    case "$3" in
      --query)
        test "$4" = --outputs
        test "$5" = /nix/store/%s
        echo /nix/store/33333333333333333333333333333333-cached
        echo "$missing" ;;
      --check-validity)
        test "$4" = --print-invalid
        if test "$scenario" = still_missing || { test "$scenario" != cached && ! test -f substitution; }; then echo "$missing"; fi ;;
      --realise)
        test "$4" = --builders && test -z "$5" && test "$6" = --max-jobs && test "$7" = 0 && test "$8" = --add-root || exit 4
        : > pinned ;;
      *) exit 5 ;;
    esac ;;
  *) exit 6 ;;
esac
`, shell, dir, scenario, a.Derivation, cat, dep)
			for _, name := range []string{"nix", "nix-store"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			err := w.validateDerivation(t.Context(), j)
			ok := scenario == "cached" || scenario == "substituted"
			if (err == nil) != ok || err != nil && wire.Safe(err).Code != "policy_denied" {
				t.Fatal(err)
			}
			for name, want := range map[string]bool{"substitution": scenario != "cached", "pinned": ok} {
				if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
					t.Fatal(name, err)
				}
			}
		})
	}
}
