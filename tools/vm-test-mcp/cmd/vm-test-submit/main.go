package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/submit"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

type overrideInputsFlag struct {
	items *[]submit.OverrideInput
}

func (f overrideInputsFlag) String() string { return "" }

func (f overrideInputsFlag) Set(raw string) error {
	input, target, ok := strings.Cut(raw, "=")
	if !ok || input == "" || target == "" || strings.HasPrefix(input, "-") || strings.HasPrefix(target, "-") {
		return errors.New("expected INPUT=REF")
	}
	*f.items = append(*f.items, submit.OverrideInput{Input: input, Target: target})
	return nil
}

func normalizeArgs(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if arg == "--override-input" || arg == "-override-input" {
			if i+2 >= len(args) {
				return nil, false
			}
			input, target := args[i+1], args[i+2]
			if input == "" || target == "" || strings.Contains(input, "=") || strings.HasPrefix(input, "-") || strings.HasPrefix(target, "-") {
				return nil, false
			}
			out = append(out, "--override-input="+input+"="+target)
			i += 2
			continue
		}
		out = append(out, arg)
		if strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=") &&
			arg != "-version" && arg != "--version" && arg != "-h" && arg != "-help" && arg != "--help" && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out, true
}

func main() { os.Exit(run()) }
func run() int {
	return runCLI(os.Args[1:], os.Stdout, os.Stderr)
}
func runCLI(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("vm-test-submit", flag.ContinueOnError)
	f.SetOutput(stderr)
	o := submit.Options{}
	version := f.Bool("version", false, "print JSON build and running-binary identity without configuration, evaluation or upload")
	configFile := f.String("config", "", "client YAML with endpoint and token: allocate, submit, observe and download evidence")
	smokeProject := f.String("smoke-project", ".", "locked project supplying nixpkgs when --config omits --test")
	timeout := f.Int("timeout-seconds", 0, "remote task deadline; 0 uses the server default")
	evidence := f.String("evidence", "all", "automatic mode: all downloads registered artifacts; manifest saves their inventory")
	f.StringVar(&o.Nix, "nix", "nix", "Nix executable in this container")
	f.StringVar(&o.Test, "test", "", "locked project test flake attribute; with --config, omission selects the smoke test")
	f.StringVar(&o.Apply, "apply", "", "optional Nix function applied to --test before driver observation")
	f.Var(overrideInputsFlag{items: &o.OverrideInputs}, "override-input", "override a flake input without modifying flake.lock (--override-input INPUT REF, repeatable)")
	f.StringVar(&o.RequestID, "request-id", "", "execution identity; generated in automatic mode, reused on retries")
	f.StringVar(&o.CacheURL, "upload-url", "", "cache upload capability URL")
	f.StringVar(&o.CacheID, "upload-id", "", "input upload ID")
	f.StringVar(&o.WorkDir, "work-dir", "", "absolute retained workspace; automatic mode defaults to tmp/agent/vm-test-runs/ID")
	f.StringVar(&o.CacheDir, "cache-dir", "", "shared local export cache; defaults to the user cache directory")
	f.Int64Var(&o.CacheBytes, "cache-bytes", 16<<30, "retained local export cache byte budget")
	f.StringVar(&o.SigningKey, "signing-key", "", "optional cache signing key trusted by administrator")
	normalized, ok := normalizeArgs(args)
	if !ok {
		f.Usage()
		return 2
	}
	if e := f.Parse(normalized); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *version {
		if err := json.NewEncoder(stdout).Encode(wire.Identity()); err != nil {
			return 1
		}
		return 0
	}
	smokeSet := false
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == "smoke-project" {
			smokeSet = true
		}
	})
	if smokeSet && (*configFile == "" || o.Test != "") {
		fmt.Fprintln(stderr, "--smoke-project applies only when --config omits --test; pass PATH#ATTR to --test or run from the project directory")
		return 2
	}
	if f.NArg() != 0 || o.CacheBytes < 1 || o.CacheDir != "" && !filepath.IsAbs(o.CacheDir) || *timeout < 0 || *timeout > 86400 ||
		(*configFile != "" && (o.CacheID != "" || o.CacheURL != "")) ||
		(*evidence != "all" && *evidence != "manifest") ||
		(o.Apply != "" && o.Test == "" && (*configFile == "" || o.WorkDir == "")) ||
		(len(o.OverrideInputs) > 0 && o.Test == "" && (*configFile == "" || o.WorkDir == "")) ||
		(*configFile == "" && (o.Test == "" || o.RequestID == "" || o.CacheID == "" || o.CacheURL == "" || o.WorkDir == "")) {
		f.Usage()
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	o.Progress = stderr
	var result any
	var e error
	if *configFile != "" {
		cfg, err := submit.LoadConnection(*configFile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		_, resumeErr := os.Stat(filepath.Join(o.WorkDir, "run.json"))
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		o.SmokeFile = filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "share", "vm-test-mcp", "vm-smoke.nix"))
		if o.Test == "" && (smokeSet || o.WorkDir == "" || os.IsNotExist(resumeErr)) {
			o.SmokeProject, err = filepath.Abs(*smokeProject)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		var raw json.RawMessage
		raw, e = submit.Run(ctx, submit.RunOptions{Options: o, Endpoint: cfg.Endpoint, Token: cfg.Token, TimeoutSeconds: *timeout, Progress: stderr, Evidence: *evidence})
		if len(raw) != 0 {
			result = raw
		}
	} else {
		var prepared map[string]any
		prepared, e = submit.Prepare(ctx, o)
		if prepared != nil {
			if *timeout != 0 {
				prepared["timeout_seconds"] = *timeout
			}
			result = prepared
		}
	}
	if result != nil {
		if err := json.NewEncoder(stdout).Encode(result); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if e != nil {
		fmt.Fprintln(stderr, e)
		return submit.ExitCode(e)
	}
	return 0
}
