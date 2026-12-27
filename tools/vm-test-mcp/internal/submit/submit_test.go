package submit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func TestGeneratedDriverLifecycle(t *testing.T) {
	if os.Getenv("VM_TEST_DRIVER_INTEGRATION") != "1" {
		t.Skip("enabled by the vm-test-submit package check with Nix and the locked driver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nix", "--extra-experimental-features", "nix-command", "eval", "--store", "dummy://", "--raw", "--expr", nixString(driverObserver))
	generated, err := cmd.Output()
	if err != nil {
		t.Fatal("evaluate generated driver observer", err)
	}
	observer := t.TempDir()
	if err := os.WriteFile(filepath.Join(observer, "sitecustomize.py"), generated, 0600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(ctx, "python3", "-B", "../../tests/test_driver_observer.py")
	cmd.Env = append(os.Environ(), "VM_TEST_OBSERVER="+observer)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated observer lifecycle: %v\n%s", err, output)
	}
}

// Expose the generated build commands through drvPath so the package check can
// execute them without building a VM or accessing a real Nix store.
func adapterBuildCommands(t *testing.T) map[string]string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	expr := `let
	  adapter = (` + Expression(strings.Repeat("a", 32)) + `);
	  plain = {
	    drvPath = "raw.drv";
	    config.hostPkgs = {
	      python3 = ` + nixString(filepath.Dir(filepath.Dir(python))) + `;
	      lib.escapeShellArg = arg: "'" + arg + "'";
	      runCommand = _: _: _: "/unused-observer";
	    };
	    overrideTestDerivation = override: {
	      drvPath = (override {
	        buildCommand = ''
	          mv "$NIX_BUILD_TOP/driver-result.json" "$out/"
	          echo "previous diagnostic" > "$out/driver-error.log"
	          report="$out/upgrade-result.json"
	          case "$REPORT" in
	            missing) ;;
	            symlink) echo "$VALID_REPORT" > "$NIX_BUILD_TOP/other"; ln -s "$NIX_BUILD_TOP/other" "$report" ;;
	            dangling) ln -s "$NIX_BUILD_TOP/missing" "$report" ;;
	            directory) mkdir "$report" ;;
	            fifo) mkfifo "$report" ;;
	            *) printf '%s\n' "$REPORT" > "$report" ;;
	          esac
	        '';
	      }).buildCommand;
	    };
	  };
	  rawCheck = plain // { upgradeWarnings = [ "allowed" ]; };
	  strict = rawCheck // { inherit rawCheck; drvPath = "strict.drv"; upgrade = rawCheck; };
	  wrapped = rawCheck // { rawCheck = wrapped; };
	in builtins.mapAttrs (_: target: (adapter target).derivation) {
	  inherit plain strict wrapped;
	  upgrade = strict.upgrade;
	  withoutList = plain // { rawCheck = plain; };
	}`
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nix", "--extra-experimental-features", "nix-command", "eval", "--store", "dummy://", "--json", "--expr", expr)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatal("evaluate adapter", err)
	}
	var commands map[string]string
	if err := wire.Decode(data, &commands); err != nil {
		t.Fatal(err)
	}
	return commands
}

func TestAdapterUpgradeResults(t *testing.T) {
	if os.Getenv("VM_TEST_DRIVER_INTEGRATION") != "1" {
		t.Skip("enabled by the vm-test-submit package check with Nix and Python")
	}
	commands := adapterBuildCommands(t)
	const clean = `{"version":1,"mode":"upgrade","job":"example","required":"passed","warnings":[]}`
	warned := strings.Replace(clean, "[]", `["allowed"]`, 1)
	build := func(t *testing.T, top, target, report string, wantExit int) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-eu", "-c", commands[target])
		cmd.Env = append(os.Environ(), "out="+filepath.Join(top, "output"), "NIX_BUILD_TOP="+top, "REPORT="+report, "VALID_REPORT="+clean)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit {
			t.Fatalf("expected build exit %d, got %v\n%s", wantExit, err, stderr.String())
		}
		return stderr.String()
	}
	for _, tc := range []struct {
		name, target, report, initial, outcome string
	}{
		{"strict warning", "strict", warned, "passed", "failed"},
		{"strict clean", "strict", clean, "passed", "passed"},
		{"upgrade warning", "upgrade", warned, "passed", "passed"},
		{"self reference", "wrapped", warned, "passed", "passed"},
		{"no allowlist", "withoutList", warned, "passed", "passed"},
		{"raw check missing", "withoutList", "missing", "passed", "failed"},
		{"missing", "upgrade", "missing", "passed", "failed"},
		{"symlink", "upgrade", "symlink", "passed", "failed"},
		{"directory", "upgrade", "directory", "passed", "failed"},
		{"fifo", "upgrade", "fifo", "passed", "failed"},
		{"malformed", "upgrade", "{", "passed", "failed"},
		{"non-object", "upgrade", "[]", "passed", "failed"},
		{"extra key", "upgrade", strings.Replace(clean, "{", `{"extra":1,`, 1), "passed", "failed"},
		{"missing key", "upgrade", strings.Replace(clean, `,"warnings":[]`, "", 1), "passed", "failed"},
		{"boolean version", "upgrade", strings.Replace(clean, "1", "true", 1), "passed", "failed"},
		{"unsupported version", "upgrade", strings.Replace(clean, "1", "2", 1), "passed", "failed"},
		{"wrong mode", "upgrade", strings.Replace(clean, "upgrade", "strict", 1), "passed", "failed"},
		{"blank job", "upgrade", strings.Replace(clean, "example", "  ", 1), "passed", "failed"},
		{"required failed", "upgrade", strings.Replace(clean, "passed", "failed", 1), "passed", "failed"},
		{"unknown warning", "upgrade", strings.Replace(warned, "allowed", "unknown", 1), "passed", "failed"},
		{"blank warning", "withoutList", strings.Replace(clean, "[]", `[" "]`, 1), "passed", "failed"},
		{"non-string warning", "withoutList", strings.Replace(clean, "[]", "[1]", 1), "passed", "failed"},
		{"wrong warnings type", "upgrade", strings.Replace(clean, "[]", "{}", 1), "passed", "failed"},
		{"unconfirmed", "strict", warned, "unconfirmed", "failed"},
		{"timeout preserved", "strict", warned, "timed_out", "timed_out"},
		{"plain", "plain", "missing", "passed", "passed"},
		{"plain with report", "plain", warned, "passed", "passed"},
		{"plain dangling link", "plain", "dangling", "passed", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := t.TempDir()
			out := filepath.Join(top, "output")
			evidence := filepath.Join(top, "vm-test-evidence")
			receipt := wire.NixTestResult{Version: 1, RunID: strings.Repeat("a", 32), Phase: "finished", Started: new(true), Outcome: tc.initial, Collection: wire.CollectionStatus{State: "complete"}}
			original := filepath.Join(top, "driver-result.json")
			if err := os.WriteFile(original, wire.JSON(receipt), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(original)
			if err != nil {
				t.Fatal(err)
			}
			if tc.outcome == "passed" {
				build(t, top, tc.target, tc.report, 0)
				if tc.report != "missing" {
					report, err := os.ReadFile(filepath.Join(out, "upgrade-result.json"))
					if err != nil || strings.TrimSpace(string(report)) != tc.report {
						t.Fatal("report was not copied", string(report), err)
					}
				}
				evidence = out
			} else {
				stderr := build(t, top, tc.target, tc.report, 1)
				if !strings.Contains(stderr, "upgrade-result.json") {
					t.Fatalf("missing validation error on stderr: %s", stderr)
				}
				if _, err := os.Lstat(out); !os.IsNotExist(err) {
					t.Fatal("failed build published output", err)
				}
				log, err := os.ReadFile(filepath.Join(evidence, "driver-error.log"))
				if err != nil || string(log) != "previous diagnostic\n"+stderr {
					t.Fatal("missing appended validation error", string(log), err)
				}
			}
			path := filepath.Join(evidence, "driver-result.json")
			if tc.initial != tc.outcome {
				if after, err := os.Stat(path); err != nil || os.SameFile(before, after) {
					t.Fatal("driver receipt was not atomically replaced", err)
				}
			}
			data, err := os.ReadFile(path)
			receipt.Outcome = tc.outcome
			var got wire.NixTestResult
			if err != nil || wire.Decode(data, &got) != nil || !reflect.DeepEqual(got, receipt) {
				t.Fatalf("unexpected driver receipt: %s (%v), want %+v", data, err, receipt)
			}
		})
	}
	t.Run("symlinked driver receipt", func(t *testing.T) {
		top := t.TempDir()
		target := filepath.Join(top, "other-receipt")
		const original = `{"outcome":"passed"}`
		if err := os.WriteFile(target, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(top, "driver-result.json")); err != nil {
			t.Fatal(err)
		}
		build(t, top, "strict", warned, 1)
		if link, err := os.Readlink(filepath.Join(top, "vm-test-evidence", "driver-result.json")); err != nil || link != target {
			t.Fatal("replaced receipt symlink", link, err)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != original {
			t.Fatal("modified receipt symlink target", string(data), err)
		}
	})
}

func TestCacheUploadReportsServerRejectionAndBoundsResponse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "input.nar")
	if err := os.WriteFile(file, []byte("cache input"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, response string
		structured     bool
	}{
		{"structured", `{"error":{"code":"invalid_path","message":"Publication requires the same directory","details":{"stage":"publication"}}}`, true},
		{"malformed", "upstream error: synthetic-capability", false},
		{"oversized", strings.Repeat("x", 65537), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != "PUT" || string(body) != "cache input" {
					t.Error("upload bytes changed", r.Method, string(body), err)
				}
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, tc.response)
			}))
			defer server.Close()
			err := uploadCacheObject(context.Background(), server.Client(), server.URL+"/files/synthetic-capability", "nar/input.nar", file)
			if err == nil || !strings.Contains(err.Error(), "nar/input.nar") || !strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "synthetic-capability") {
				t.Fatal("missing object/status or leaked capability", err)
			}
			var failure *wire.Error
			if errors.As(err, &failure) != tc.structured {
				t.Fatal("invalid response accepted as a server error", err)
			}
			if tc.structured && (failure.Code != "invalid_path" || failure.Details["stage"] != "publication" || failure.Details["boundary"] != "cache_upload" || failure.Details["object"] != "nar/input.nar" || failure.Details["http_status"] != 409) {
				t.Fatal("server rejection lost its cause or boundary", failure)
			}
		})
	}
}

type uploadFailureTransport struct{}

func (uploadFailureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, &url.Error{Op: "Put", URL: r.URL.String(), Err: context.DeadlineExceeded}
}

func TestCacheUploadTimeoutOmitsCapability(t *testing.T) {
	file := filepath.Join(t.TempDir(), "input.nar")
	if err := os.WriteFile(file, []byte("cache input"), 0600); err != nil {
		t.Fatal(err)
	}
	err := uploadCacheObject(context.Background(), &http.Client{Transport: uploadFailureTransport{}}, "https://fixture.invalid/files/synthetic-capability", "nar/input.nar", file)
	var failure *wire.Error
	if !errors.As(err, &failure) || failure.Code != "backend_timeout" || strings.Contains(err.Error(), "synthetic-capability") || !strings.Contains(err.Error(), "nar/input.nar") {
		t.Fatal("upload timeout lost its classification or disclosed the URL", err)
	}
}

func TestRetryReusesEvaluationAndUploadsStandardCache(t *testing.T) {
	f, run, trace := newRunFixture(t)
	o := run.Options
	o.RequestID = "manual-run"
	o.CacheID = wire.ID()
	o.CacheURL = f.url + "/files/capability-secret"
	for range 2 {
		result, err := Prepare(context.Background(), o)
		if err != nil || result["upload_id"] != o.CacheID {
			t.Fatal(result, err)
		}
		o.CacheID = wire.ID()
	}
	data, err := os.ReadFile(trace)
	if err != nil || string(data) != "eval\nbuild\npath-info\ncopy\npath-info\ncopy\n" {
		t.Fatal(string(data), err)
	}
	f.mu.Lock()
	uploads := f.uploads
	f.mu.Unlock()
	if uploads != 5 {
		t.Fatal("second manifest did not reuse verified objects", uploads)
	}
	if _, err = os.Lstat(filepath.Join(o.WorkDir, "derivation")); err != nil {
		t.Fatal("manual preparation lost its GC root", err)
	}
	o.RequestID = "other-run"
	if _, err = Prepare(context.Background(), o); err == nil {
		t.Fatal("submission identity replaced")
	}
}

func TestManifestRejectionApplyAndEmptyDirectoryTightening(t *testing.T) {
	rejectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_manifest","message":"Nix cache manifest requires a store .drv derivation path"}}`)
	}))
	defer rejectServer.Close()

	err := uploadManifest(context.Background(), rejectServer.Client(), Options{CacheURL: rejectServer.URL + "/files/secret-cap"}, nil, wire.UploadManifest{UploadID: wire.ID()})
	var structured *wire.Error
	if !errors.As(err, &structured) || structured.Code != "invalid_manifest" || structured.Details["boundary"] != "manifest_upload" || structured.Details["http_status"] != 400 || strings.Contains(err.Error(), "secret-cap") {
		t.Fatalf("manifest error lost structured cause or leaked secret: %v", err)
	}

	f, run, _ := newRunFixture(t)
	base := t.TempDir()
	workDir := filepath.Join(base, "precreated-work")
	cacheDir := filepath.Join(base, "precreated-cache")
	if err := os.Mkdir(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cacheDir, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cacheDir, 0750); err != nil {
		t.Fatal(err)
	}

	drv := "/nix/store/" + strings.Repeat("0", 32) + "-apply.drv"
	meta := Metadata{Derivation: drv, System: "x86_64-linux", ForceAccel: true, Nodes: []string{"node1"}, Containers: []string{}}
	evalArgsFile := filepath.Join(base, "eval-args")
	exe := filepath.Join(base, "fake-nix-large")
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	infoName := strings.Repeat("0", 32) + ".narinfo"
	largeRefs := strings.Repeat(strings.Repeat("1", 32)+"-dep ", 3500)
	script := "#!" + shell + "\ncase \"$1\" in\n" +
		"eval) printf '%s\\n' \"$@\" > '" + evalArgsFile + "'; printf '%s\\n' '" + string(wire.JSON(meta)) + "';;\n" +
		"build) ln -sfn \"$5\" \"$4\";;\n" +
		"path-info) printf '%s\\n' '" + drv + "';;\n" +
		"copy) vm_test_cache=${4#file://}; vm_test_cache=${vm_test_cache%%\\?*}; mkdir -p \"$vm_test_cache/nar\"; printf synthetic > \"$vm_test_cache/nar/fixture.nar.xz\"; printf 'References: %s\\nURL: nar/fixture.nar.xz\\n' '" + largeRefs + "' > \"$vm_test_cache/" + infoName + "\";;\n*) exit 1;;\nesac\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	o := run.Options
	o.Nix = exe
	o.WorkDir = workDir
	o.CacheDir = cacheDir
	o.Apply = "test: test // { passthru = {}; }"
	o.OverrideInputs = []OverrideInput{{Input: "core", Target: "git+file:///synthetic/core?dir=infra"}}
	o.RequestID = "apply-run"
	o.CacheID = wire.ID()
	o.CacheURL = f.url + "/files/capability-secret"
	if _, err := Prepare(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{workDir, cacheDir} {
		fi, statErr := os.Stat(dir)
		if statErr != nil || fi.Mode().Perm() != 0700 {
			t.Fatalf("directory %s was not tightened to 0700: %v %v", dir, fi, statErr)
		}
	}
	evalArgs, err := os.ReadFile(evalArgsFile)
	if err != nil || !strings.Contains(string(evalArgs), "--override-input\ncore\ngit+file:///synthetic/core?dir=infra\n") || !strings.Contains(string(evalArgs), "((test: test // { passthru = {}; }) t)") {
		t.Fatalf("override-input or apply expression not passed to nix eval: %s %v", string(evalArgs), err)
	}
	o.CacheID = wire.ID()
	o.OverrideInputs = []OverrideInput{{Input: "core", Target: "git+file:///synthetic/other"}}
	if _, err := Prepare(context.Background(), o); err == nil {
		t.Fatal("changed override-input reused saved evaluation")
	}
	o.OverrideInputs = []OverrideInput{{Input: "core", Target: "git+file:///synthetic/core?dir=infra"}}
	o.Apply = "test: test"
	if _, err := Prepare(context.Background(), o); err == nil {
		t.Fatal("changed apply expression reused saved evaluation")
	}

	nonEmpty := filepath.Join(base, "non-empty-0755")
	if err := os.Mkdir(nonEmpty, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(nonEmpty, 0755)
	if err := os.WriteFile(filepath.Join(nonEmpty, "existing"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	o.WorkDir = nonEmpty
	if _, err := Prepare(context.Background(), o); err == nil || !strings.Contains(err.Error(), "0755") {
		t.Fatalf("non-empty 0755 work-dir accepted or omitted actual mode: %v", err)
	}
}
