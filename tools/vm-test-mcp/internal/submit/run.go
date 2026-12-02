package submit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hellodword/agents-misc/vm-test-mcp/internal/safefs"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type RunOptions struct {
	Options
	Endpoint, Token string
	Evidence        string
	TimeoutSeconds  int
	Progress        io.Writer
}

// run.json contains retry identities and receipts, never bearer/capability tokens.
type runRecord struct {
	Endpoint       string          `json:"endpoint"`
	RequestID      string          `json:"request_id"`
	Test           string          `json:"test"`
	Apply          string          `json:"apply,omitempty"`
	OverrideInputs []OverrideInput `json:"override_inputs,omitempty"`
	SmokeProject   string          `json:"smoke_project"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	CacheAttempt   int             `json:"cache_attempt"`
	CacheID        string          `json:"upload_id,omitempty"`
	Submission     map[string]any  `json:"submission,omitempty"`
	TaskID         string          `json:"execution_id,omitempty"`
	ReleaseInputs  bool            `json:"release_inputs,omitempty"`
}

type receipt struct {
	ID     string          `json:"id"`
	State  string          `json:"state"`
	Result json.RawMessage `json:"result"`
	Error  *wire.Error     `json:"error"`
}

type bearerTransport struct{ token string }

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(r)
}

func call(ctx context.Context, session *mcp.ClientSession, name string, args any, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 660*time.Second)
	defer cancel()
	r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	raw, err := json.Marshal(r.StructuredContent)
	if err != nil {
		return err
	}
	if r.IsError {
		var failure struct {
			Error *wire.Error `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && failure.Error != nil {
			return failure.Error
		}
		return fmt.Errorf("%s failed", name)
	}
	if string(raw) == "null" {
		return fmt.Errorf("%s returned no structured result", name)
	}
	return json.Unmarshal(raw, result)
}

type waitReference struct {
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Condition    string `json:"condition"`
	SeenRevision int64  `json:"seen_revision,omitempty"`
}
type waitResponse struct {
	Reason  string `json:"reason"`
	Targets []struct {
		Summary  json.RawMessage `json:"summary"`
		Revision int64           `json:"revision"`
	} `json:"targets"`
	Continue []waitReference `json:"continue"`
}

func mutate(ctx context.Context, session *mcp.ClientSession, name string, args any, result any) error {
	var reply struct {
		Operation receipt      `json:"operation"`
		Wait      waitResponse `json:"wait"`
	}
	if err := call(ctx, session, name, args, &reply); err != nil {
		return err
	}
	operation := reply.Operation
	if !wire.IDPattern.MatchString(operation.ID) {
		return fmt.Errorf("invalid operation ID")
	}
	for operation.State == "pending" {
		var response waitResponse
		if err := call(ctx, session, "wait", map[string]any{"targets": []waitReference{{Kind: "operation", ID: operation.ID, Condition: "complete"}}}, &response); err != nil {
			return err
		}
		if len(response.Targets) != 1 {
			return fmt.Errorf("invalid operation wait response")
		}
		if err := json.Unmarshal(response.Targets[0].Summary, &operation); err != nil {
			return err
		}
	}
	if operation.State != "succeeded" {
		if operation.Error != nil {
			return operation.Error
		}
		return fmt.Errorf("operation %s is %s; inspect the original receipt", operation.ID, operation.State)
	}
	return json.Unmarshal(operation.Result, result)
}

// Run submits through MCP and follows the durable task until cleanup finishes.
// Interrupting this client leaves the remote task running; reusing WorkDir resumes.
func Run(ctx context.Context, o RunOptions) (json.RawMessage, error) {
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if o.TimeoutSeconds < 0 || o.TimeoutSeconds > 86400 {
		return nil, usage("timeout-seconds must be between 0 and 86400")
	}
	if o.WorkDir != "" && !filepath.IsAbs(o.WorkDir) {
		return nil, usage("work-dir must be an absolute task-owned directory")
	}
	if o.SigningKey != "" && !filepath.IsAbs(o.SigningKey) {
		return nil, usage("signing-key must be absolute")
	}
	if o.CacheDir != "" && !filepath.IsAbs(o.CacheDir) {
		return nil, usage("cache-dir must be absolute")
	}
	if o.WorkDir == "" {
		if o.RequestID == "" {
			o.RequestID = "nixos-" + wire.ID()
		}
		// IDs become a directory component only after validation.
		if !requestIDPattern.MatchString(o.RequestID) {
			return nil, usage("invalid request ID")
		}
		var err error
		o.WorkDir, err = filepath.Abs(filepath.Join("tmp", "agent", "vm-test-runs", o.RequestID))
		if err != nil {
			return nil, err
		}
	}
	if o.Apply != "" && o.SmokeProject != "" {
		return nil, usage("apply requires an explicit --test attribute")
	}
	if !wire.ValidText(o.Apply, 32768) {
		return nil, usage("invalid apply expression")
	}
	if err := validateOverrides(o.Options); err != nil {
		return nil, err
	}
	root, err := safefs.ClientPrivate(o.WorkDir, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	j := runRecord{Endpoint: o.Endpoint, RequestID: o.RequestID, Test: o.Test, Apply: o.Apply, OverrideInputs: o.OverrideInputs, SmokeProject: o.SmokeProject, TimeoutSeconds: o.TimeoutSeconds}
	if old, err := root.Read("run.json", 1<<20); err == nil {
		if err := wire.Decode(old, &j); err != nil {
			return nil, err
		}
		if o.TimeoutSeconds == 0 {
			o.TimeoutSeconds = j.TimeoutSeconds
		}
		if o.Test == "" && o.SmokeProject == "" {
			o.Test, o.SmokeProject = j.Test, j.SmokeProject
			if o.Apply == "" {
				o.Apply = j.Apply
			}
			if len(o.OverrideInputs) == 0 {
				o.OverrideInputs = j.OverrideInputs
			}
		}
		if j.Endpoint != o.Endpoint || j.Test != o.Test || j.Apply != o.Apply || !slices.Equal(j.OverrideInputs, o.OverrideInputs) || j.SmokeProject != o.SmokeProject || j.TimeoutSeconds != o.TimeoutSeconds || o.RequestID != "" && j.RequestID != o.RequestID {
			return nil, usage("work-dir belongs to a different submission; reuse its original arguments")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if j.RequestID == "" {
		j.RequestID = "nixos-" + wire.ID()
	}
	if !requestIDPattern.MatchString(j.RequestID) {
		return nil, usage("invalid request ID")
	}
	o.RequestID = j.RequestID
	save := func() error {
		_, _, err := root.Write("run.json", bytes.NewReader(wire.JSON(j)), 1<<20)
		return err
	}
	if err := save(); err != nil {
		return nil, err
	}
	cleanupInputs := func() {
		if !j.ReleaseInputs {
			return
		}
		err := root.Remove("inputs/derivation")
		if err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(o.Progress, "Local derivation root cleanup pending: %v; resume this workspace\n", err)
			return
		}
		j.ReleaseInputs = false
		if err = save(); err != nil {
			fmt.Fprintf(o.Progress, "Local cleanup journal update: %v; resume this workspace\n", err)
		}
	}
	cleanupInputs()
	fmt.Fprintf(o.Progress, "Request: %s\nWorkspace: %s\n", j.RequestID, o.WorkDir)
	client := mcp.NewClient(&mcp.Implementation{Name: "vm-test-submit", Version: wire.Version}, nil)
	httpClient := &http.Client{Transport: bearerTransport{o.Token}, Timeout: 660 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return fmt.Errorf("MCP redirects are not allowed")
	}}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: o.Endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to MCP: %w", err)
	}
	defer session.Close()
	for j.TaskID == "" {
		if j.Submission == nil {
			var description struct {
				Protocol wire.Protocol `json:"protocol"`
				Backends map[string]struct {
					Available bool   `json:"available"`
					Reason    string `json:"waiting_reason"`
				} `json:"backends"`
			}
			if err := call(ctx, session, "service_get", map[string]any{}, &description); err != nil {
				return nil, err
			}
			if err := wire.RequireProtocol(description.Protocol, "input_objects", "failure_evidence", "evidence_collection"); err != nil {
				return nil, err
			}
			// Busy execution resources can accept queued work. The controller
			// waits for the active backend's cleanup before starting this task.
			if b := description.Backends["nixos"]; !b.Available && b.Reason != "virtualbox_running" && b.Reason != "worker_busy" {
				return nil, fmt.Errorf("NixOS backend unavailable: %s", b.Reason)
			}
			var transfer struct {
				ID    string `json:"id"`
				URL   string `json:"url"`
				State string `json:"state"`
			}
			if j.CacheID == "" {
				if err := mutate(ctx, session, "upload_create", map[string]any{"request_id": fmt.Sprintf("input-%x", sha256.Sum256(wire.JSON([]any{j.RequestID, j.CacheAttempt}))), "kind": "cache"}, &transfer); err != nil {
					return nil, err
				}
				if !wire.IDPattern.MatchString(transfer.ID) {
					return nil, fmt.Errorf("invalid transfer ID")
				}
				j.CacheID = transfer.ID
				if err := save(); err != nil {
					return nil, err
				}
			}
			// Capability credentials are minted by reads and never replayed from receipts.
			if err := call(ctx, session, "upload_get", map[string]any{"upload_id": j.CacheID}, &transfer); err != nil {
				if failure, ok := err.(*wire.Error); ok && failure.Code == "not_found" {
					// No submission was journaled, so this input was never sent
					// to nix_job_create. Reserve a fresh input for the saved derivation.
					j.CacheID = ""
					j.CacheAttempt++
					if err = save(); err != nil {
						return nil, err
					}
					cleanupInputs()
					continue
				}
				return nil, err
			}
			if transfer.State != "open" && transfer.State != "ready" {
				return nil, fmt.Errorf("input upload is unavailable; inspect its retained execution")
			}
			o.CacheID, o.CacheURL = j.CacheID, transfer.URL
			fmt.Fprintln(o.Progress, "Evaluating and uploading the test closure…")
			inputOptions := o.Options
			inputOptions.WorkDir = filepath.Join(o.WorkDir, "inputs")
			inputOptions.Progress = o.Progress
			j.Submission, err = Prepare(ctx, inputOptions)
			if err != nil {
				return nil, err
			}
			if o.TimeoutSeconds != 0 {
				j.Submission["timeout_seconds"] = o.TimeoutSeconds
			}
			// Persist the exact request before sending it. A lost reply must not
			// allocate another input or start a new execution.
			if err := save(); err != nil {
				return nil, err
			}
		}
		var task struct {
			ID string `json:"id"`
		}
		if err := mutate(ctx, session, "nix_job_create", j.Submission, &task); err != nil {
			// Admission checks the retained request receipt before its upload.
			// A missing input therefore proves this request was not accepted.
			if failure, ok := err.(*wire.Error); ok && failure.Code == "not_found" {
				j.Submission = nil
				j.CacheID = ""
				j.CacheAttempt++
				if err = save(); err != nil {
					return nil, err
				}
				cleanupInputs()
				continue
			}
			return nil, err
		}
		if !wire.IDPattern.MatchString(task.ID) {
			return nil, fmt.Errorf("invalid task ID")
		}
		j.TaskID = task.ID
		j.ReleaseInputs = true
		if err := save(); err != nil {
			return nil, err
		}
		cleanupInputs()
	}
	fmt.Fprintf(o.Progress, "Task: %s\n", j.TaskID)
	return observe(ctx, session, root, j.TaskID, o)
}

func observe(ctx context.Context, session *mcp.ClientSession, root *safefs.Root, id string, o RunOptions) (json.RawMessage, error) {
	log, err := root.OpenFile("task.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	st, err := log.Stat()
	if err != nil {
		return nil, err
	}
	offset := st.Size()
	previous := ""
	var raw json.RawMessage
	if err := call(ctx, session, "nix_job_get", map[string]any{"execution_id": id}, &raw); err != nil {
		return nil, err
	}
	refs := []waitReference{{Kind: "nix_job", ID: id, Condition: "complete"}}
	for {
		var task struct {
			Phase     string
			Result    struct{ Termination, Conclusion string }
			Resources struct{ State string }
			Evidence  struct{ State string }
		}
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, err
		}
		if status := task.Phase + "/" + task.Resources.State + "/" + task.Evidence.State; status != previous {
			fmt.Fprintln(o.Progress, status)
			previous = status
		}
		for {
			var chunk struct {
				Data       string `json:"data"`
				NextOffset int64  `json:"next_offset"`
				EOF        bool   `json:"eof"`
			}
			if err := call(ctx, session, "execution_log", map[string]any{"execution_id": id, "offset": offset}, &chunk); err != nil {
				if failure, ok := err.(*wire.Error); ok && failure.Code == "not_found" {
					break // Queued tasks may not have a log yet.
				}
				return nil, err
			}
			data, err := base64.StdEncoding.DecodeString(chunk.Data)
			if err != nil || chunk.NextOffset != offset+int64(len(data)) || len(data) == 0 && !chunk.EOF {
				return nil, fmt.Errorf("invalid task log offset or data")
			}
			if _, err := log.Write(data); err != nil {
				return nil, err
			}
			if err := log.Sync(); err != nil {
				return nil, err
			}
			offset = chunk.NextOffset
			if chunk.EOF {
				break
			}
		}
		terminal := task.Phase == "ended"
		released := task.Resources.State == "released" || task.Resources.State == "unallocated"
		if terminal && ((released && task.Evidence.State == "complete") || task.Resources.State == "blocked" || task.Evidence.State == "blocked") {
			downloads, downloadErr := collectEvidence(ctx, session, root, id, o.Evidence, o.Progress)
			var result map[string]any
			if err := json.Unmarshal(raw, &result); err != nil {
				return nil, err
			}
			complete := 0
			for _, file := range downloads.Files {
				if file.State == "complete" {
					complete++
				}
			}
			result["downloads"] = map[string]any{"state": downloads.State, "manifest": downloads.Manifest, "files": len(downloads.Files), "complete": complete}
			raw = wire.JSON(result)
			if _, _, err := root.Write("result.json", bytes.NewReader(raw), 4<<20); err != nil {
				return nil, err
			}
			if downloadErr != nil {
				return raw, fmt.Errorf("task %s evidence download: %w", id, downloadErr)
			}
			if task.Result.Termination != "finished" || task.Result.Conclusion != "passed" || !released || task.Evidence.State != "complete" {
				return raw, fmt.Errorf("task %s: state=%s conclusion=%s resources=%s evidence=%s", id, task.Result.Termination, task.Result.Conclusion, task.Resources.State, task.Evidence.State)
			}
			return raw, nil
		}
		var response waitResponse
		if err := call(ctx, session, "wait", map[string]any{"targets": refs}, &response); err != nil {
			return nil, fmt.Errorf("job %s remains on the server; resume with --work-dir %q: %w", id, o.WorkDir, err)
		}
		if len(response.Targets) != 1 {
			return nil, fmt.Errorf("invalid job wait response")
		}
		raw = response.Targets[0].Summary
		refs = response.Continue
	}
}
