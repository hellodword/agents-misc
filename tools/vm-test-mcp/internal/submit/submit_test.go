package submit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func evalNix(t *testing.T, format, expr string) []byte {
	t.Helper()
	if os.Getenv("VM_TEST_DRIVER_INTEGRATION") != "1" {
		t.Skip("enabled by the vm-test-submit package check with Nix and the locked driver")
	}
	cmd := exec.CommandContext(t.Context(), "nix", "--extra-experimental-features", "nix-command", "eval", "--store", "dummy://", format, "--expr", expr)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestGeneratedDriverLifecycle(t *testing.T) {
	observer := t.TempDir()
	if err := os.WriteFile(filepath.Join(observer, "sitecustomize.py"), evalNix(t, "--raw", nixString(driverObserver)), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-B", "../../tests/test_driver_observer.py")
	cmd.Env = append(os.Environ(), "VM_TEST_OBSERVER="+observer)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated observer lifecycle: %v\n%s", err, output)
	}
}

func TestAdapterUpgradeResults(t *testing.T) {
	python := exec.Command("python3").Path
	// Expose buildCommand as drvPath to run the adapter without building a VM.
	expr := `let
	  adapter = (` + Expression(strings.Repeat("a", 32)) + `);
	  plain = {
	    drvPath = "raw.drv";
	    config.hostPkgs = {
	      python3 = ` + nixString(filepath.Dir(filepath.Dir(python))) + `;
	      lib.escapeShellArg = arg: "'" + arg + "'";
	      runCommand = _: _: _: ".";
	    };
	    overrideTestDerivation = override: {
	      drvPath = (override {
	        buildCommand = ''
	          echo '{"outcome":"passed","phase":"finished"}' > "$out/driver-result.json"
	          if [[ -n "$REPORT" ]]; then echo "$REPORT" > "$out/upgrade-result.json"; fi
	        '';
	      }).buildCommand;
	    };
	  };
	  rawCheck = plain // { upgradeWarnings = [ "allowed" ]; };
	  strict = rawCheck // { inherit rawCheck; drvPath = "strict.drv"; upgrade = rawCheck; };
	in builtins.mapAttrs (_: target: (adapter target).derivation) { inherit plain strict; upgrade = strict.upgrade; }`
	var commands map[string]string
	if err := wire.Decode(evalNix(t, "--json", expr), &commands); err != nil {
		t.Fatal(err)
	}

	check := func(target, report, want string) {
		t.Helper()
		top := t.TempDir()
		out := filepath.Join(top, "output")
		cmd := exec.CommandContext(t.Context(), "bash", "-eu", "-c", commands[target])
		cmd.Env = append(os.Environ(), "out="+out, "NIX_BUILD_TOP="+top, "REPORT="+report)
		output, err := cmd.CombinedOutput()
		if want == "failed" {
			if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(output), "upgrade-result.json") {
				t.Fatalf("%s: expected validation failure, got %v: %s", target, err, output)
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				t.Fatal("failed build published output", err)
			}
			out = filepath.Join(top, "vm-test-evidence")
			if log, err := os.ReadFile(filepath.Join(out, "driver-error.log")); err != nil || string(log) != string(output) {
				t.Fatalf("missing validation log: %s (%v)", log, err)
			}
		} else if err != nil {
			t.Fatalf("%s: %v: %s", target, err, output)
		} else if report != "" {
			if data, err := os.ReadFile(filepath.Join(out, "upgrade-result.json")); err != nil || strings.TrimSpace(string(data)) != report {
				t.Fatal("upgrade report was not published", err)
			}
		}
		data, err := os.ReadFile(filepath.Join(out, "driver-result.json"))
		var receipt wire.NixTestResult
		if err != nil || wire.Decode(data, &receipt) != nil || receipt.Outcome != want || receipt.Phase != "finished" {
			t.Fatalf("%s: receipt %s (%v), want %s", target, data, err, want)
		}
	}
	const warned = `{"version":1,"mode":"upgrade","job":"example","required":"passed","warnings":["allowed"]}`
	check("plain", "", "passed")
	check("strict", warned, "failed")
	check("upgrade", warned, "passed")
	for _, report := range []string{strings.Replace(warned, "allowed", "unknown", 1), ""} {
		check("upgrade", report, "failed")
	}
}
