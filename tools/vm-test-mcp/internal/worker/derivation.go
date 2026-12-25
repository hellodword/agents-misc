package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

const maxDerivationBytes = 128 << 20

type derivation struct {
	System     string         `json:"system"`
	Env        map[string]any `json:"env"`
	Structured map[string]any `json:"structuredAttrs"`
	Outputs    map[string]struct {
		Hash json.RawMessage `json:"hash"`
	} `json:"outputs"`
}

func derivationPolicy(data []byte, a Request) ([]string, error) {
	var graph struct {
		Version     int                   `json:"version"`
		Derivations map[string]derivation `json:"derivations"`
	}
	if err := json.Unmarshal(data, &graph); err != nil {
		return nil, err
	}
	root := a.Derivation
	switch graph.Version {
	case 0:
		if err := json.Unmarshal(data, &graph.Derivations); err != nil {
			return nil, err
		}
	case 4:
		root = filepath.Base(root)
	default:
		return nil, wire.Fail("policy_denied", "Unsupported derivation JSON version")
	}
	if _, ok := graph.Derivations[root]; !ok {
		return nil, wire.Fail("policy_denied", "Missing test derivation")
	}
	var fixed []string
	for name, d := range graph.Derivations {
		if raw, ok := d.Env["__json"]; ok {
			text, ok := raw.(string)
			if !ok || d.Structured != nil || json.Unmarshal([]byte(text), &d.Structured) != nil || d.Structured == nil {
				return nil, wire.Fail("policy_denied", "Invalid structured derivation attributes")
			}
		}
		isFixed := false
		for _, attrs := range []map[string]any{d.Env, d.Structured} {
			for _, key := range []string{"__noChroot", "__sandboxProfile", "impureHostDeps", "__impureHostDeps", "__impure"} {
				if _, ok := attrs[key]; ok {
					return nil, wire.Fail("policy_denied", "Derivation requests a sandbox exception")
				}
			}
			_, hash := attrs["outputHash"]
			_, algo := attrs["outputHashAlgo"]
			isFixed = isFixed || hash || algo
		}
		for _, out := range d.Outputs {
			isFixed = isFixed || out.Hash != nil
		}
		if name == root && (isFixed || !d.testRoot(a)) {
			return nil, wire.Fail("policy_denied", "Expected a sandboxed KVM test derivation")
		}
		if isFixed {
			if graph.Version == 4 {
				name = "/nix/store/" + name
			}
			if !wire.StorePattern.MatchString(name) || !strings.HasSuffix(name, ".drv") {
				return nil, wire.Fail("policy_denied", "Invalid fixed-output derivation path")
			}
			fixed = append(fixed, name)
		}
	}
	slices.Sort(fixed)
	return fixed, nil
}

func (d derivation) testRoot(a Request) bool {
	attrs := d.Env
	features, _ := attrs["requiredSystemFeatures"].(string)
	kvm := slices.Contains(strings.Fields(features), "kvm")
	local := attrs["allowSubstitutes"] == ""
	if d.Structured != nil {
		attrs = d.Structured
		list, _ := attrs["requiredSystemFeatures"].([]any)
		kvm = slices.Contains(list, any("kvm"))
		local = attrs["allowSubstitutes"] == false
	}
	return kvm && local && d.System == a.System && wire.IDPattern.MatchString(a.RunID) &&
		attrs["vmTestRunID"] == a.RunID && attrs["vmTestAdapterVersion"] == "1"
}

func (w *Worker) validateDerivation(ctx context.Context, j *Job) error {
	c := w.command(ctx, "derivation", "show", "--recursive", "--store", w.store(j), j.Request.Derivation)
	var output bytes.Buffer
	c.Stdout = &capped{w: &output, max: maxDerivationBytes + 1}
	err := w.runClient(j, c)
	w.processResult(j, "validate", c)
	if err != nil {
		return err
	}
	if output.Len() > maxDerivationBytes {
		return wire.Fail("limit_exceeded", "Derivation graph exceeds 128 MiB")
	}
	fixed, err := derivationPolicy(output.Bytes(), j.Request)
	if err != nil {
		return err
	}
	for i := 0; i < len(fixed); i += 512 {
		if err := w.ensureFixedOutputs(ctx, j, fixed[i:min(i+512, len(fixed))], i); err != nil {
			return err
		}
	}
	return nil
}

// Query the session store for computed output paths. Version 4 omits them
// from fixed outputs and builder environment variables are user-controlled.
func (w *Worker) storeCommand(ctx context.Context, j *Job, args ...string) *exec.Cmd {
	program := filepath.Join(filepath.Dir(w.cfg.Nix), "nix-store")
	return nixCommand(ctx, program, append([]string{"--store", w.store(j)}, args...)...)
}

func (w *Worker) storePaths(ctx context.Context, j *Job, paths []string, args ...string) ([]string, error) {
	c := w.storeCommand(ctx, j, args...)
	c.Args = append(c.Args, paths...)
	var output strings.Builder
	const limit = 4 << 20
	c.Stdout = &capped{w: &output, max: limit + 1}
	err := w.runClient(j, c)
	w.processResult(j, "validate", c)
	if err != nil || output.Len() > limit {
		return nil, wire.Fail("policy_denied", "Cannot verify fixed outputs in the session store")
	}
	result := strings.Fields(output.String())
	for _, p := range result {
		if !wire.StorePattern.MatchString(p) || strings.HasSuffix(p, ".drv") {
			return nil, wire.Fail("policy_denied", "Expected a fixed output store path")
		}
	}
	return result, nil
}

func (w *Worker) ensureFixedOutputs(ctx context.Context, j *Job, batch []string, index int) error {
	outputs, err := w.storePaths(ctx, j, batch, "--query", "--outputs")
	if err != nil || len(outputs) == 0 {
		return wire.Fail("policy_denied", "Cannot resolve fixed output paths")
	}
	missing, err := w.storePaths(ctx, j, outputs, "--check-validity", "--print-invalid")
	if err != nil {
		return err
	}
	if len(missing) != 0 {
		c := w.command(ctx, "build", "--store", w.store(j), "--builders", "", "--max-jobs", "0", "--no-link")
		c.Args = append(c.Args, missing...)
		err = w.runClient(j, c)
		w.processResult(j, "validate", c)
		if err != nil {
			return wire.Fail("policy_denied", "Fixed outputs require a trusted substitute")
		}
		missing, err = w.storePaths(ctx, j, missing, "--check-validity", "--print-invalid")
		if err != nil || len(missing) != 0 {
			return wire.Fail("policy_denied", "Fixed outputs are missing from the session store")
		}
	}
	// Keep the verified paths alive across the transition to the test build.
	root := filepath.Join(w.root.Path, j.Request.TaskID, fmt.Sprintf("fixed-%d-root", index))
	c := w.storeCommand(ctx, j, "--realise", "--builders", "", "--max-jobs", "0", "--add-root", root)
	c.Args = append(c.Args, outputs...)
	err = w.runClient(j, c)
	w.processResult(j, "validate", c)
	if err != nil {
		return wire.Fail("policy_denied", "Cannot retain fixed outputs for the test build")
	}
	return nil
}
