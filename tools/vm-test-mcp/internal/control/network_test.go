package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/network"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

type heartbeatBackend struct {
	fakeBackend
	mode     atomic.Int32
	calls    atomic.Int32
	applying chan bool
	outcome  chan error
}

func (f *heartbeatBackend) Network(ctx context.Context, task *Task, protected []string, recover bool) (string, error) {
	f.calls.Add(1)
	if f.applying != nil {
		select {
		case f.applying <- task.lab().Internet:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		select {
		case err := <-f.outcome:
			if err != nil {
				return "", networkStage(err, "policy_apply")
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	switch f.mode.Load() {
	case 1:
		<-ctx.Done()
		return "", networkStage(ctx.Err(), "router_probe")
	case 2:
		return "", networkStage(wire.Fail("network_degraded", "Router identity changed"), "router_identity")
	}
	return f.fakeBackend.Network(ctx, task, protected, recover)
}

func networkBeforeFirstLease(t *testing.T) (*Server, *Task, *Runtime, *heartbeatBackend) {
	t.Helper()
	f := &heartbeatBackend{}
	s, task, r := fixtureLab(t, f, time.Second)
	task.lab().Network = "pending"
	task.lab().LAN, task.lab().Egress, task.lab().DHCP, task.lab().Internet = s.cfg.VirtualBox.Network.LAN, "host", true, true
	for i, n := range task.lab().Nodes {
		n.IPv4, n.MAC = fmt.Sprintf("10.77.0.%d", i+2), fmt.Sprintf("08:00:27:00:00:%02x", i+1)
	}
	return s, task, r, f
}

func networkFixture(t *testing.T) (*Server, *Task, *Runtime, *heartbeatBackend) {
	t.Helper()
	s, task, r, f := networkBeforeFirstLease(t)
	if err := s.refreshNetworkContext(context.Background(), task, r, false); err != nil {
		t.Fatal(err)
	}
	return s, task, r, f
}

func TestNetworkChangePublishesPendingUntilRouterConfirms(t *testing.T) {
	s, task, r, backend := networkFixture(t)
	inspect := func(internet bool, state string) float64 {
		t.Helper()
		view := taskView(t, s, task.ID)
		if view["internet"] != internet || view["network"].(map[string]any)["state"] != state {
			t.Fatalf("expected internet=%t, state=%s, got %+v", internet, state, view)
		}
		return view["revision"].(float64)
	}
	original := inspect(true, "ready")
	s.heartbeatNetwork(t.Context(), task, r)
	if inspect(true, "ready") != original {
		t.Fatal("lease renewal changed the business revision")
	}
	backend.applying = make(chan bool, 1)
	backend.outcome = make(chan error, 1)
	apply := func(internet, recover bool, failure error) {
		t.Helper()
		result := make(chan error, 1)
		a := NetworkRequest{}
		if !recover {
			a.Internet = &internet
		}
		go func() { _, err := s.changeNetwork(task.ID, a, recover); result <- err }()
		select {
		case sent := <-backend.applying:
			if sent != internet {
				t.Fatal("router received wrong policy", sent)
			}
		case err := <-result:
			t.Fatal("update did not reach router", err)
		case <-time.After(5 * time.Second):
			t.Fatal("router did not receive policy")
		}
		pending := inspect(internet, "pending")
		if pending <= original {
			t.Fatal("unconfirmed change did not advance the revision")
		}
		backend.outcome <- failure
		err := <-result
		if (failure == nil) != (err == nil) {
			t.Fatal("unexpected apply result", err)
		}
		state := "ready"
		if failure != nil {
			state = "degraded"
		}
		original = inspect(internet, state)
		if original <= pending {
			t.Fatal("policy outcome did not advance revision")
		}
	}
	apply(false, false, nil)
	apply(true, false, wire.Fail("backend_timeout", "router did not confirm"))
	apply(true, true, nil)
}

func TestNetworkChangeCannotRenewAnExpiredLease(t *testing.T) {
	s, task, _, backend := networkFixture(t)
	task.lab().NetworkLeaseExpires = time.Now().Add(-time.Second)
	calls := backend.calls.Load()
	_, err := s.changeNetwork(task.ID, NetworkRequest{Internet: new(false)}, false)
	if err == nil || wire.Safe(err).Code != "network_lease_expired" || backend.calls.Load() != calls {
		t.Fatal("pending change bypassed lease expiry", err)
	}
	view := taskView(t, s, task.ID)
	if view["internet"] != false || view["network"].(map[string]any)["state"] != "degraded" {
		t.Fatal("failed change lost the declaration needed for recovery", view)
	}
}

func TestHeartbeatCannotRenewAcrossLeaseDeadline(t *testing.T) {
	s, task, r, backend := networkFixture(t)
	backend.mode.Store(1)
	previous := time.Now().UTC().Add(200 * time.Millisecond)
	task.lab().NetworkLeaseExpires = previous
	calls := backend.calls.Load()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	s.heartbeatNetwork(ctx, task, r)
	a := task.lab().NetworkObservation
	if backend.calls.Load() == calls || ctx.Err() != nil || !a.Deadline.Equal(previous) || a.Error == nil || a.Error.Code != "network_lease_expired" || task.lab().Network != "degraded" || !task.lab().NetworkLeaseExpires.Equal(previous) {
		t.Fatal("in-flight renewal exceeded the confirmed lease", a, task.Public())
	}
}

type endpointPolicyBackend struct {
	*heartbeatBackend
	entries    []network.Entry
	opened     int
	onEndpoint func(bool)
	failClose  bool
}

func (b *endpointPolicyBackend) Network(ctx context.Context, task *Task, protected []string, recover bool) (string, error) {
	b.entries = taskPolicy(task, "10.0.2.0/24", 30, protected).Entries
	return b.heartbeatBackend.Network(ctx, task, protected, recover)
}
func (b *endpointPolicyBackend) Endpoint(_ context.Context, _ *Task, _ *Endpoint, open bool) error {
	if b.onEndpoint != nil {
		b.onEndpoint(open)
	}
	if open {
		b.opened++
	} else if b.failClose {
		return wire.Fail("backend_error", "NAT release failed")
	}
	return nil
}

func TestEndpointOpenRollsBackExpiredLease(t *testing.T) {
	s, task, r, backend := networkFixture(t)
	var released bool
	s.backend = &endpointPolicyBackend{heartbeatBackend: backend, onEndpoint: func(open bool) {
		if open {
			task.lab().NetworkLeaseExpires = time.Now()
		}
		released = !open
	}}
	node := NodeID{TaskID: TaskID{task.ID}, NodeID: task.lab().Nodes[0].ID}
	_, err := s.createEndpoint(EndpointRequest{NodeChange: NodeChange{NodeID: node}, Protocol: "tcp", Port: 8080}, wire.ID())
	if err == nil || wire.Safe(err).Code != "network_lease_expired" || !released || len(r.relays) != 0 || task.lab().Endpoints[0].State != "suspended" {
		t.Fatal(err, released, task.Public())
	}
}

func TestEndpointCloseExcludesPublicationDuringRecovery(t *testing.T) {
	for _, failClose := range []bool{false, true} {
		t.Run(fmt.Sprintf("release_failure=%v", failClose), func(t *testing.T) {
			s, task, r, backend := networkFixture(t)
			b := &endpointPolicyBackend{heartbeatBackend: backend, failClose: failClose}
			s.backend = b
			entry := &Endpoint{ID: wire.ID(), NodeID: task.lab().Nodes[0].ID, State: "open", Protocol: "tcp", GuestPort: 8080, RouterPort: 20000, LoopbackPort: 20000, HostPort: 20001}
			task.lab().Endpoints = []*Endpoint{entry}
			if err := s.refreshNetworkContext(t.Context(), task, r, false); err != nil || len(b.entries) != 1 {
				t.Fatal("baseline endpoint missing", err, b.entries)
			}
			revision := func() float64 { return taskView(t, s, task.ID)["revision"].(float64) }
			before := revision()
			args := CloseEndpointRequest{TaskID: TaskID{task.ID}, EndpointID: entry.ID}
			_, err := s.closeEndpoint(args)
			if failClose {
				if err == nil || entry.State != "release_failed" || task.lab().Network != "degraded" {
					t.Fatal("release failure lost ownership", err, task.Public())
				}
				b.failClose = false
				_, err = s.changeNetwork(task.ID, NetworkRequest{}, true)
				if err != nil || len(b.entries) != 0 || b.opened != 0 || len(r.relays) != 0 || entry.State != "release_failed" {
					t.Fatal("recovery republished a withdrawn endpoint", err, b.entries, b.opened, entry.State)
				}
				_, err = s.closeEndpoint(args)
			}
			after := revision()
			if err != nil || len(b.entries) != 0 || entry.State != "closed" || after <= before {
				t.Fatal("endpoint still published after release", err, b.entries, entry.State, before, after)
			}
			s.heartbeatNetwork(t.Context(), task, r)
			if revision() != after {
				t.Fatal("heartbeat had to reconcile a closed endpoint")
			}
		})
	}
}

func TestOneLateHeartbeatPreservesLeaseAndReconcilesWithoutRecovery(t *testing.T) {
	s, task, r, f := networkFixture(t)
	command := &Command{ID: wire.ID(), NodeID: task.lab().Nodes[0].ID, CommandStatus: wire.CommandStatus{State: "running"}}
	task.lab().Commands = append(task.lab().Commands, command)
	task.lab().Endpoints = append(task.lab().Endpoints, &Endpoint{ID: wire.ID(), State: "open", Protocol: "tcp", GuestPort: 8080, RouterPort: 20000})
	// Establish a baseline with the declared entry before simulating a late probe.
	task.lab().Endpoints[0].NodeID = task.lab().Nodes[0].ID
	if err := s.refreshNetworkContext(context.Background(), task, r, false); err != nil {
		t.Fatal(err)
	}
	lastLease := task.lab().NetworkLeaseExpires
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	echoDone := make(chan struct{})
	go func() {
		defer close(echoDone)
		if conn, err := listener.Accept(); err == nil {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}
	}()
	relay, err := OpenRelay(r.ctx, "tcp", "127.0.0.1", 0, listener.Addr().String(), []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	r.relays[task.lab().Endpoints[0].ID] = relay
	conn, err := net.DialTimeout("tcp", relay.address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	assertEcho := func() {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		if _, err := conn.Write([]byte("fixture")); err != nil {
			t.Fatal("existing endpoint connection lost", err)
		}
		var buf [7]byte
		if _, err := io.ReadFull(conn, buf[:]); err != nil || string(buf[:]) != "fixture" {
			t.Fatal("existing endpoint connection did not return its payload", err)
		}
	}
	assertEcho()
	f.mode.Store(1)
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Millisecond)
	s.heartbeatNetwork(ctx, task, r)
	cancel()
	if task.lab().Network != "suspect" || task.lab().Endpoints[0].State != "open" || !task.lab().NetworkLeaseExpires.Equal(lastLease) || command.State != "running" {
		t.Fatal("late observation tore down a valid unchanged lease", task.Public())
	}
	assertEcho()
	a := task.lab().NetworkObservation
	if a.Error.Code != "backend_timeout" || a.Stage != "router_probe" || a.BudgetMS <= 0 || a.ExecutionMS <= 0 || a.Finished.Before(a.Started) {
		t.Fatal("missing bounded failure attribution", a)
	}
	f.mode.Store(0)
	ctx, cancel = context.WithTimeout(r.ctx, time.Second)
	s.heartbeatNetwork(ctx, task, r)
	cancel()
	if task.lab().Network != "ready" || len(task.lab().Commands) != 1 || task.lab().Commands[0].ID != command.ID || task.lab().NetworkObservation.Error != nil {
		t.Fatal("reconciliation replayed work or failed to confirm router", task.Public())
	}
	assertEcho()
	items, _, err := s.db.Events(context.Background(), task.ID, 0, 50)
	if err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	var events []struct {
		Code    string `json:"code"`
		Details struct {
			Observation *NetworkAttempt `json:"observation"`
			Lease       time.Time       `json:"lease_expires"`
		} `json:"details"`
	}
	// Event envelopes contain lifecycle fields too; decode without rejecting them.
	if err := json.Unmarshal(wire.JSON(items), &events); err != nil || events[0].Code != "network_observation_late" || events[0].Details.Observation.Error.Code != "backend_timeout" || events[0].Details.Lease.IsZero() || events[1].Code != "network_confirmed" {
		t.Fatal(events, err)
	}
	f.mode.Store(2)
	s.heartbeatNetwork(r.ctx, task, r)
	if task.lab().Network != "degraded" || task.lab().Endpoints[0].State != "suspended" || command.State != "running" {
		t.Fatal("identity failure did not isolate network from command result")
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var buf [1]byte
	if n, err := conn.Read(buf[:]); n != 0 || err == nil {
		t.Fatal("degraded network left its established relay open", n, err)
	}
	<-echoDone
}

func TestHeartbeatLockAndExecutionShareOneDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, task, r, f := networkFixture(t)
		lock := s.nodeLock(r, "network")
		lock.Lock()
		time.AfterFunc(45*time.Millisecond, lock.Unlock)
		f.mode.Store(1)
		ctx, cancel := context.WithTimeout(r.ctx, 80*time.Millisecond)
		defer cancel()
		started := time.Now()
		s.heartbeatNetwork(ctx, task, r)
		a := task.lab().NetworkObservation
		if time.Since(started) != 80*time.Millisecond || a.BudgetMS != 80 || a.LockWaitMS < 45 || a.ExecutionMS == 0 || a.LockWaitMS+a.ExecutionMS != 80 || task.lab().Network != "suspect" {
			t.Fatal("lock and execution got independent timeout budgets", a, time.Since(started), task.lab().Network)
		}
	})
}

func TestLeaseExpiryAndIdentityFailureRequireExplicitRecovery(t *testing.T) {
	for _, failure := range []string{"lease", "identity", "changed_protection"} {
		t.Run(failure, func(t *testing.T) {
			s, task, r, f := networkFixture(t)
			switch failure {
			case "lease":
				task.lab().NetworkUpdated = time.Now().Add(-time.Minute)
				task.lab().NetworkLeaseExpires = task.lab().NetworkUpdated.Add(15 * time.Second)
			case "identity":
				f.mode.Store(2)
			case "changed_protection":
				s.cfg.VirtualBox.Network.Protected = append(s.cfg.VirtualBox.Network.Protected, "8.8.8.8/32")
				f.mode.Store(1)
			}
			calls := f.calls.Load()
			ctx, cancel := context.WithTimeout(r.ctx, 30*time.Millisecond)
			s.heartbeatNetwork(ctx, task, r)
			cancel()
			if task.lab().Network != "degraded" || task.lab().NetworkObservation.Error == nil {
				t.Fatal("unconfirmed protection remained usable", task.Public())
			}
			if failure == "lease" && (f.calls.Load() != calls || task.lab().NetworkObservation.Error.Code != "network_lease_expired") {
				t.Fatal("expired lease was automatically renewed", task.lab().NetworkObservation)
			}
			f.mode.Store(0)
			calls = f.calls.Load()
			s.heartbeatNetwork(context.Background(), task, r)
			if task.lab().Network != "degraded" || f.calls.Load() != calls {
				t.Fatal("degraded network recovered without explicit request")
			}
			if err := s.refreshNetworkContext(context.Background(), task, r, true); err != nil || task.lab().Network != "ready" {
				t.Fatal("explicit validated recovery failed", err)
			}
		})
	}
}

func TestStaleLeaseExpiryCannotDegradeNewConfirmation(t *testing.T) {
	s, task, r, _ := networkFixture(t)
	s.degrade(task, r, wire.Fail("network_lease_expired", "An earlier observer saw an expired lease"))
	if task.lab().Network != "ready" {
		t.Fatal("stale expiry suspended a new lease")
	}
}

func TestNetworkRecoverAllowedWhileLabPreparing(t *testing.T) {
	s, task, r, backend := networkBeforeFirstLease(t)
	s.mu.Lock()
	task.State = "preparing"
	task.lab().Router.Preparation.Stage = "ready"
	s.mu.Unlock()
	if _, err := s.changeNetwork(task.ID, NetworkRequest{}, true); err == nil || wire.Safe(err).Code != "invalid_state" || backend.calls.Load() != 0 {
		t.Fatalf("recovery raced the first router policy: %v", err)
	}
	if err := s.refreshNetworkContext(t.Context(), task, r, false); err != nil {
		t.Fatal(err)
	}
	s.degrade(task, r, wire.Fail("network_degraded", "Router restarted while nodes were preparing"))
	if task.lab().Network != "degraded" {
		t.Fatalf("expected degraded network, got %s", task.lab().Network)
	}
	if _, err := s.changeNetwork(task.ID, NetworkRequest{}, false); wire.Safe(err).Code != "invalid_state" {
		t.Fatalf("expected network_set to require running lab, got %v", err)
	}
	if _, err := s.changeNetwork(task.ID, NetworkRequest{}, true); err != nil {
		t.Fatalf("expected network_recover during preparing to succeed, got %v", err)
	}
	if task.lab().Network != "ready" {
		t.Fatalf("expected recovered network to be ready, got %s", task.lab().Network)
	}
}
