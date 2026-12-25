package control

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/config"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/nixos"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func TestCloneIdentityBindsResolvedSnapshotAndEffectiveHardware(t *testing.T) {
	spec := config.Template{Kind: "windows", VM: "source-alias", Snapshot: wire.UUID(), Username: "synthetic-private-user", Password: "synthetic-private-password", CPUs: 2, MemoryMiB: 4096}
	info := map[string]string{"firmware": "EFI", "graphicscontroller": "vboxsvga", "accelerate3d": "off", "cpus": "2", "memory": "4096", "CfgFile": "/private/machine/path", "GUI/Title": "private title"}
	source := wire.UUID()
	one := cloneIdentity(spec, source, info)
	if one.State != "observed_clone" || one.Observed.IsZero() || one.Hardware["firmware"] != "EFI" || len(one.SourceSHA256) != 64 || len(one.HardwareSHA256) != 64 {
		t.Fatal(one)
	}
	two := cloneIdentity(spec, wire.UUID(), info)
	if one.SourceSHA256 == two.SourceSHA256 || one.ConfiguredSHA256 != two.ConfiguredSHA256 {
		t.Fatal("alias reassignment lost resolved source identity")
	}
	info["accelerate3d"] = "on"
	three := cloneIdentity(spec, source, info)
	if one.SourceSHA256 != three.SourceSHA256 || one.HardwareSHA256 == three.HardwareSHA256 {
		t.Fatal("hardware changes lost identity")
	}
	spec.Snapshot = wire.UUID()
	four := cloneIdentity(spec, source, info)
	if four.SourceSHA256 == three.SourceSHA256 || four.ConfiguredSHA256 == three.ConfiguredSHA256 {
		t.Fatal("snapshot changes lost identity")
	}
	text := string(wire.JSON(one))
	for _, private := range []string{source, spec.Password, spec.Username, "/private/", "private title"} {
		if strings.Contains(text, private) {
			t.Fatal("identity disclosed private metadata")
		}
	}
}

type probeClient struct {
	nixos.Client
	instance string
	entered  chan struct{}
}

func (p *probeClient) Call(ctx context.Context, _ string, _ any) (json.RawMessage, error) {
	if ctx.Done() != nil {
		close(p.entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return wire.JSON(map[string]any{"instance_id": p.instance, "build": wire.Identity(), "executor": map[string]bool{"ready": true}}), nil
}

func TestConcurrentProbePreservesWorkerIdentity(t *testing.T) {
	client := &probeClient{instance: wire.ID(), entered: make(chan struct{})}
	b := &Backends{VBoxBackend: &VBoxBackend{}, NixBackend: &nixos.Backend{Client: client}}
	if reason, err := b.Available(context.Background(), "nixos"); err != nil || reason != "" {
		t.Fatal(reason, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = b.Available(ctx, "nixos")
	}()
	<-client.entered
	during := b.WorkerInstance()
	cancel()
	<-done
	if during != client.instance || b.WorkerInstance() != client.instance {
		t.Fatal("worker observation lost during probe", during, b.WorkerInstance())
	}
}
