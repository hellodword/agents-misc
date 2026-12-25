package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDefaultBusinessWaitAndDisconnect(t *testing.T) {
	s, _ := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := wire.JSON(LabRequest{RequestID: "business", Nodes: []NodeRequest{}})
	result, err := s.Call(ctx, "lab_create", raw)
	if err != nil {
		t.Fatal(err)
	}
	reply := result.(map[string]any)
	var op Operation
	if err := json.Unmarshal(wire.JSON(reply["operation"]), &op); err != nil {
		t.Fatal(err)
	}
	if reply["wait"].(WaitResult).Targets[0].Summary.(map[string]any)["phase"] != "running" {
		t.Fatal(reply)
	}
	// A different queued creation survives observation cancellation.
	request := wire.JSON(LabRequest{RequestID: "disconnected", Nodes: []NodeRequest{}})
	observer, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	_, err = s.Call(observer, "lab_create", request)
	stop()
	if err == nil {
		t.Fatal("observer should time out")
	}
	s.mu.Lock()
	receipt, err := s.requestOperation("lab_create", "disconnected")
	pending := clone(receipt)
	s.mu.Unlock()
	if err != nil || pending == nil || pending.TaskID == "" {
		t.Fatal("accepted target was lost")
	}
	ended, err := s.Call(ctx, "lab_cancel", wire.JSON(TaskChange{Change: Change{"release"}, TaskID: TaskID{op.TaskID}}))
	if err != nil {
		t.Fatal(err)
	}
	if !ended.(map[string]any)["wait"].(WaitResult).Targets[0].Satisfied {
		t.Fatal(ended)
	}
	again, err := s.Call(ctx, "lab_create", request)
	if err != nil {
		t.Fatal(err)
	}
	if again.(map[string]any)["operation"].(map[string]any)["id"] != pending.ID {
		t.Fatal("observation retried the effect")
	}
	_, err = s.Call(ctx, "lab_cancel", wire.JSON(TaskChange{Change: Change{"release-disconnected"}, TaskID: TaskID{pending.TaskID}}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaitRevisionsMultiTargetAndOutput(t *testing.T) {
	s, err := New(testConfig(t), &fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, second := newTask("lab", 60), newTask("lab", 60)
	s.tasks = []*Task{first, second}
	s.save(first)
	s.save(second)
	req := WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: first.ID, Condition: "complete"}, {Kind: "lab", ID: second.ID, Condition: "ready"}}}
	result, err := s.wait(context.Background(), req, 5*time.Millisecond)
	if err != nil || result.Reason != "timeout" || len(result.Continue) != 2 {
		t.Fatal(result, err)
	}
	revision := result.Continue[0].SeenRevision
	s.mu.Lock()
	first.lab().NetworkUpdated = time.Now()
	first.lab().NetworkLeaseExpires = time.Now().Add(time.Hour)
	s.save(first)
	s.mu.Unlock()
	result, err = s.wait(context.Background(), WaitRequest{Targets: result.Continue}, 5*time.Millisecond)
	if err != nil || result.Reason != "timeout" || result.Continue[0].SeenRevision != revision {
		t.Fatal("heartbeat advanced ordinary revision", result, err)
	}
	second.State = "running"
	s.save(second)
	result, err = s.wait(context.Background(), req, time.Second)
	if err != nil || result.Reason != "satisfied" || !result.Targets[1].Satisfied {
		t.Fatal(result, err)
	}
	out := WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: first.ID, Condition: "output"}}}
	result, err = s.wait(context.Background(), out, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.root.MkdirAll("tasks/"+first.ID, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(s.root.Path, "tasks", first.ID, "task.log"), []byte("output"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = s.wait(context.Background(), WaitRequest{Targets: result.Continue}, time.Second)
	if err != nil || result.Reason != "satisfied" {
		t.Fatal(result, err)
	}
	first.State = "failed"
	first.Cleanup = "required"
	s.save(first)
	result, err = s.wait(context.Background(), WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: first.ID, Condition: "complete", SeenRevision: revision}}}, time.Second)
	if err != nil || result.Reason != "attention" {
		t.Fatal(result, err)
	}
	result, err = s.wait(context.Background(), WaitRequest{Targets: result.Continue}, 5*time.Millisecond)
	if err != nil || result.Reason != "timeout" {
		t.Fatal("same fault woke observer again", result, err)
	}
	nixJob := newTask("nixos", 60)
	now := time.Now().UTC()
	nixJob.State, nixJob.Conclusion, nixJob.Cleanup, nixJob.Ended = "failed", "inconclusive", "complete", &now
	nixJob.nix().Dispatched = true
	nixJob.nix().NixExecution = &wire.NixExecution{Resources: wire.NixResources{State: "released"}, Evidence: wire.NixEvidence{State: "pending"}}
	nixJob.nix().Evidence = wire.NixEvidence{State: "pending"}
	s.tasks = append(s.tasks, nixJob)
	s.save(nixJob)
	result, err = s.wait(context.Background(), WaitRequest{Targets: []WaitTarget{{Kind: "nix_job", ID: nixJob.ID, Condition: "complete"}}}, 15*time.Millisecond)
	if err != nil || result.Reason != "timeout" || result.Targets[0].Satisfied || result.Targets[0].Attention {
		t.Fatal("pending evidence woke complete wait early", result, err)
	}
	nixJob.nix().Evidence.State = "complete"
	s.save(nixJob)
	result, err = s.wait(context.Background(), WaitRequest{Targets: result.Continue}, time.Second)
	if err != nil || result.Reason != "satisfied" || !result.Targets[0].Satisfied {
		t.Fatal("settled nix_job did not satisfy complete wait", result, err)
	}
}

func TestDeletedTargetPreservesReceiptAndOtherWaitTargets(t *testing.T) {
	s, _ := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	created, err := s.Call(ctx, "lab_create", wire.JSON(LabRequest{RequestID: "deleted-target", Nodes: []NodeRequest{}}))
	if err != nil {
		t.Fatal(err)
	}
	id := created.(map[string]any)["wait"].(WaitResult).Targets[0].ID
	stop := TaskChange{Change: Change{"deleted-stop"}, TaskID: TaskID{id}}
	ended, err := s.Call(ctx, "lab_cancel", wire.JSON(stop))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Call(ctx, "execution_delete", wire.JSON(ExecutionChange{Change: Change{"delete-summary"}, ExecutionID: id})); err != nil {
		t.Fatal(err)
	}
	again, err := s.Call(ctx, "lab_cancel", wire.JSON(stop))
	if err != nil || string(wire.JSON(again.(map[string]any)["operation"])) != string(wire.JSON(ended.(map[string]any)["operation"])) {
		t.Fatal("deleted target lost its idempotency receipt", again, err)
	}
	other, err := s.Call(ctx, "lab_create", wire.JSON(LabRequest{RequestID: "remaining-target", Nodes: []NodeRequest{}}))
	if err != nil {
		t.Fatal(err)
	}
	otherID := other.(map[string]any)["wait"].(WaitResult).Targets[0].ID
	result, err := s.wait(ctx, WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: id, Condition: "complete"}, {Kind: "lab", ID: otherID, Condition: "complete"}}}, time.Second)
	if err != nil || result.Reason != "unavailable" || result.Targets[0].Unavailable == nil || len(result.Continue) != 1 || result.Continue[0].ID != otherID {
		t.Fatal(result, err)
	}
	finished, err := s.Call(ctx, "lab_cancel", wire.JSON(TaskChange{Change: Change{"remaining-stop"}, TaskID: TaskID{otherID}}))
	if err != nil || !finished.(map[string]any)["wait"].(WaitResult).Targets[0].Satisfied {
		t.Fatal(finished, err)
	}
}

func TestReadinessWaitAllowsGuestBootButReportsRuntimeFailure(t *testing.T) {
	s, err := New(testConfig(t), &fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lab := newTask("lab", 3600)
	lab.State = "preparing"
	node := &Node{ID: wire.ID(), NodeRequest: NodeRequest{Name: "booting"}, State: "running"}
	node.Preparation.Stage = "guest_control"
	node.Health.Commands.State = "unavailable"
	node.Health.GuestControl.State = "unavailable"
	lab.lab().Nodes = []*Node{node}
	s.tasks = []*Task{lab}
	s.save(lab)
	result, err := s.wait(context.Background(), WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: lab.ID, Condition: "ready"}}}, 5*time.Millisecond, true)
	if err != nil || result.Reason != "timeout" || result.Targets[0].Attention {
		t.Fatal("normal boot interrupted readiness wait", result, err)
	}
	lab.State = "running"
	node.Preparation.Stage = "ready"
	s.save(lab)
	result, err = s.wait(context.Background(), WaitRequest{Targets: []WaitTarget{{Kind: "lab", ID: lab.ID, Condition: "complete"}}}, time.Second)
	if err != nil || result.Reason != "attention" || !result.Targets[0].Attention {
		t.Fatal("runtime failure did not interrupt wait", result, err)
	}
}

func TestStartupInterruptsOnlyRecoveredExecutions(t *testing.T) {
	cfg := testConfig(t)
	s, err := New(cfg, &fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	old := newTask("lab", 60)
	s.save(old)
	s.Close()
	s, err = New(cfg, &fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Start()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		v, _ := s.task(old.ID)
		return v.State == "interrupted" && v.Cleanup == "complete"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := s.Call(ctx, "lab_create", wire.JSON(LabRequest{RequestID: "fresh-after-recovery", Nodes: []NodeRequest{}}))
	if err != nil || !v.(map[string]any)["wait"].(WaitResult).Targets[0].Satisfied {
		t.Fatal(v, err)
	}
}

func streamableClient(t *testing.T) (*Server, *mcp.ClientSession) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Service.Hosts, cfg.Service.Origins = nil, nil
	s, err := New(cfg, &fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Start()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "transport-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: testBearerTransport{token: cfg.Service.Token}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: httpClient, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return s, session
}

func TestStreamableHTTPCancellationRetainsQueuedExecution(t *testing.T) {
	_, session := streamableClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lab_create", Arguments: LabRequest{RequestID: "http-occupier", Nodes: []NodeRequest{}}})
	if err != nil || first.IsError {
		t.Fatal(first, err)
	}
	occupier := first.StructuredContent.(map[string]any)["operation"].(map[string]any)["execution_id"].(string)
	shortCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
	_, err = session.CallTool(shortCtx, &mcp.CallToolParams{Name: "lab_create", Arguments: LabRequest{RequestID: "http-cancelled", Nodes: []NodeRequest{}}})
	stop()
	if err == nil {
		t.Fatal("expected Streamable HTTP call cancellation")
	}
	zero := 0
	reconciled, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lab_create", Arguments: LabRequest{RequestID: "http-cancelled", Nodes: []NodeRequest{}, WaitSeconds: &zero}})
	if err != nil || reconciled.IsError {
		t.Fatal(reconciled, err)
	}
	queued := reconciled.StructuredContent.(map[string]any)["operation"].(map[string]any)["execution_id"].(string)
	for _, id := range []string{queued, occupier} {
		ended, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lab_cancel", Arguments: TaskChange{Change: Change{"stop-" + id}, TaskID: TaskID{id}}})
		if err != nil || ended.IsError {
			t.Fatal(id, ended, err)
		}
	}
}

type testBearerTransport struct{ token string }

func (t testBearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(clone)
}

func TestFiniteCommandsWaitForGroupAndRetainedOutput(t *testing.T) {
	s, f := testServer(t)
	lab := createLab(t, s, "finite-lab")
	args := StartRequest{NodeChange: NodeChange{Change: Change{"finite-work"}, NodeID: NodeID{TaskID: TaskID{lab.ID}, NodeID: lab.lab().Nodes[0].ID}}, Argv: []string{"example"}, ExpectedExitCodes: []int{7}}
	result := make(chan any, 1)
	failure := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go func() {
		v, err := s.Call(ctx, "command_start", wire.JSON(args))
		if err != nil {
			failure <- err
		} else {
			result <- v
		}
	}()
	var id string
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, task := range s.tasks {
			if task.ID == lab.ID && len(task.lab().Commands) > 0 {
				id = task.lab().Commands[0].ID
				return true
			}
		}
		return false
	})
	select {
	case v := <-result:
		t.Fatal("finite command returned before exit", v)
	case err := <-failure:
		t.Fatal(err)
	case <-time.After(150 * time.Millisecond):
	}
	zero := 7
	f.mu.Lock()
	f.commandState[id] = wire.CommandStatus{State: "exited", Final: true, ExitCode: &zero, Termination: &wire.Termination{GroupStopped: true, ProcessExited: true, Source: "guest_supervisor"}}
	f.mu.Unlock()
	select {
	case v := <-result:
		if state := v.(map[string]any)["wait"].(WaitResult).Targets[0]; !state.Satisfied || state.Attention || !strings.Contains(string(wire.JSON(state.Summary)), `"outcome":"expected_exit"`) {
			t.Fatal(v)
		}
	case err := <-failure:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	args.RequestID = "explicit-service"
	args.Mode = "service"
	v, err := s.Call(ctx, "command_start", wire.JSON(args))
	if err != nil {
		t.Fatal(err)
	}
	state := v.(map[string]any)["wait"].(WaitResult).Targets[0]
	if !state.Satisfied || state.Condition != "started" {
		t.Fatal(state)
	}
	zeroBudget := 0
	args.RequestID = "finite-zero-wait"
	args.Mode = "finite"
	args.WaitSeconds = &zeroBudget
	nonBlocking, err := s.Call(ctx, "command_start", wire.JSON(args))
	if err != nil {
		t.Fatal(err)
	}
	snap := nonBlocking.(map[string]any)
	initial := snap["operation"].(map[string]any)
	cont := snap["wait"].(WaitResult).Continue
	if len(cont) != 1 || initial["state"] == "pending" && (cont[0].Kind != "operation" || cont[0].ID != initial["id"]) {
		t.Fatal("missing or premature command continuation", snap)
	}
	args.WaitSeconds = new(1)
	repeated, err := s.Call(ctx, "command_start", wire.JSON(args))
	if err != nil {
		t.Fatal(err)
	}
	reply := repeated.(map[string]any)
	op := reply["operation"].(map[string]any)
	target := reply["wait"].(WaitResult).Targets[0]
	if op["id"] != initial["id"] || op["state"] != "succeeded" || target.ID != initial["target_id"] || target.Kind != "command" || target.Condition != "complete" {
		t.Fatal("retry failed to follow original dispatch to a single command", reply)
	}
}
