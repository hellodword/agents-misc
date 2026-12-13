package router

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/network"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

func TestPolicyRequestCannotMasqueradeAsAppliedState(t *testing.T) {
	dir := t.TempDir()
	p := network.Policy{LAN: "10.77.0.0/24", WAN: "10.0.2.0/24", LeaseSeconds: 15, DHCP: true, Internet: true, Egress: "host", Nodes: []network.Lease{{Name: "one", MAC: "08:00:27:11:22:33", IPv4: "10.77.0.2"}}}
	if e := os.WriteFile(filepath.Join(dir, "policy.json"), wire.JSON(p), 0600); e != nil {
		t.Fatal(e)
	}
	leased, blocked := false, false
	renewals := 0
	var staged int
	calls := []string{}
	healthy := true
	run := func(_ context.Context, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if !healthy && name == "systemctl" {
			return fmt.Errorf("dns down")
		}
		return nil
	}
	nft := func(_ context.Context, transaction string) error {
		if strings.Contains(transaction, "delete element inet vm_test alive") && !leased {
			return fmt.Errorf("expired lease")
		}
		if strings.Contains(transaction, "insert rule inet vm_test forward drop") {
			staged++
			blocked = true
		}
		if strings.Contains(transaction, "destroy table") {
			staged++
			leased, blocked = false, false
		}
		if strings.Contains(transaction, "add element inet vm_test alive { 0.0.0.0/0 timeout 15s }") {
			leased = true
			renewals++
		}
		return nil
	}
	if e := apply(context.Background(), p, true, dir, run, nft); e != nil {
		t.Fatal(e)
	}
	if staged == 0 || !leased {
		t.Fatal("initial policy skipped")
	}
	data, e := os.ReadFile(filepath.Join(dir, "dnsmasq.conf"))
	if e != nil || !strings.Contains(string(data), "one.lab.test,10.77.0.2") {
		t.Fatal("DHCP/DNS not configured", e)
	}
	calls = nil
	staged = 0
	if err := apply(t.Context(), p, false, dir, run, nft); err != nil || staged != 0 || !leased || renewals != 2 || slices.Contains(calls, "systemctl restart vm-test-dnsmasq.service") {
		t.Fatal("heartbeat did not exclusively renew a healthy lease", err, calls)
	}
	healthy = false
	if err := apply(t.Context(), p, false, dir, run, nft); err == nil || renewals != 2 {
		t.Fatal("unhealthy heartbeat renewed lease")
	}
	healthy, leased = true, false
	if err := apply(t.Context(), p, false, dir, run, nft); err == nil || leased {
		t.Fatal("heartbeat revived an expired lease")
	}
	p.Internet = false
	if err := apply(t.Context(), p, false, dir, run, nft); err == nil || leased {
		t.Fatal("policy replacement revived an expired lease")
	}
	p.Internet = true
	if err := apply(t.Context(), p, true, dir, run, nft); err != nil || !leased {
		t.Fatal("explicit recovery did not reestablish the lease", err)
	}
	healthy = false
	p.Internet = false
	calls = nil
	if err := apply(t.Context(), p, false, dir, run, nft); err == nil || !blocked || !slices.Contains(calls, "conntrack -D --mark 0") || slices.Contains(calls, "conntrack -D --mark 1") {
		t.Fatal("failed offline transition renewed lease or revoked the wrong connections", calls)
	}
	healthy = true
	calls = nil
	if err := apply(t.Context(), p, true, dir, run, nft); err != nil || !leased || !slices.Contains(calls, "systemctl restart vm-test-dnsmasq.service") {
		t.Fatal("retry skipped an unconfirmed configuration", err, calls)
	}
}

func TestRevocationConfirmsEmptySelection(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!" + shell + `
case "$1" in
  -D) exit 1 ;;
  -L) echo "$FLOWS" ;;
  *) exit 2 ;;
esac
`
	if err = os.WriteFile(filepath.Join(dir, "conntrack"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("FLOWS", "")
	if err := revoke(t.Context(), run, "0"); err != nil {
		t.Fatal("empty selection blocked policy", err)
	}
	t.Setenv("FLOWS", "tcp ESTABLISHED")
	if err := revoke(t.Context(), run, "0"); err == nil {
		t.Fatal("live connections survived a failed revocation")
	}
}
