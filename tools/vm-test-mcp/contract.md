# VM Test MCP contract

## Transport and identity

`/mcp` implements official SDK Streamable HTTP and returns concise workflow guidance
in `InitializeResult.instructions`. Every request requires the configured
Bearer token. Empty or omitted Host/Origin allowlists permit any value; nonempty
lists require exact matches (requests without Origin remain allowed).
JSON is bounded to 1 MiB and depth 64, rejects duplicate fields, and tool arguments
reject unknown fields (reporting `details.unknown_fields` and `details.allowed_fields`). YAML configuration rejects unknown/duplicate fields and
multiple documents. Timestamps are UTC RFC3339. All token holders share authority.

`service_get.protocol` reports protocol version 1 and the supported capabilities:
`input_objects`, `failure_evidence`, `evidence_collection`, `expected_exit_codes`
and `execution_recovery`. Clients check the version and the capabilities they use.
Build/source identities describe each independently packaged executable.

`service_get.build`, worker backend identity and guest `build` identify the running
binaries by SHA-256, platform, Go version and linked source ID. The Nix product
links the filtered source identity into controller, worker, client and both guest
binaries; a development build without it reports `source_state: unlinked`.
`--version` on these executables emits the same JSON without configuration or
state access. Linux fingerprints `/proc/self/exe`, preserving the old running
image's identity after an executable path is replaced. A source label or version
alone does not establish deployment or acceptance.

Windows `guest.command_service` reports the resident service's build, protocol,
heartbeat and process creation identity. Readiness requires a fresh privileged
heartbeat from that live process and the same binary hash as the probed guest
executable. Updating only one executable cannot establish readiness. Linux uses
the installed executable for each systemd transient supervisor; its per-command
process identity is retained in command status.

Guest command protocol 2 confirms `started` after process launch, separates durable
stdin delivery from `written_input_sequence` in the child OS pipe, and reports an
OS boot identity for power readiness. Windows command and resident service binaries
must agree on the protocol/build; Linux supervisors use the installed matching
executable. Application consumption remains an application assertion. This protocol
belongs to VirtualBox guest supervision; NixOS tests use their Nix test driver.

Template metadata carries a configured fingerprint. Each cloned node records
`identity` from the resolved source UUID/snapshot and effective observed hardware,
including firmware and graphics settings when reported. Fingerprints omit source
names, UUIDs, private paths and credentials; they identify the selected snapshot
and configuration, not a full disk-content digest. Actual guest builds are
observed separately. VirtualBox guest ACPI S3 sleep and S4 hibernation are
unsupported (known backend limitation). Hypervisor pause/resume is supported and
is a separate operation. New-user Secret Service behavior remains unverified
without scoped execution evidence; input delivery alone is not application success.

Service-generated execution/node/command/upload/evidence/operation IDs are 32 lowercase
hex digits. Caller `request_id` is 1–128 ASCII identifier characters
(`A-Z a-z 0-9 _ . : -`, first character alphanumeric), scoped per `(tool, request_id)` so distinct tools maintain independent idempotency namespaces. Every mutation requires it.
Fixed defaults are normalized before hashing and observation-only `wait_seconds` is excluded from the request digest; environment-dependent defaults are
frozen at admission. The same ID and normalized parameters return the original
receipt, even after its target has been deleted; changed parameters return
`request_conflict`. Receipts have `pending`, `succeeded`, `failed` or
`uncertain` state, plus `id`, `request_id`, `tool`, `created`, `result` or `error`.
The response contains `operation` and `wait`; `operation_get` reads the same receipt.
Request digest, target ID, receipt and dispatch intent commit together before dispatch.
Receipts retain typed result identifiers and outcomes; credentials, command bodies
and complete resource snapshots are read separately. Dispatch stages are `prepared`,
`dispatched`, `unknown` and `confirmed`. Restart resumes a prepared intent after
execution recovery; an unconfirmed dispatched effect becomes `uncertain`. Native
input is never automatically repeated after an uncertain dispatch.

Errors are MCP tool errors with structured `{"error":{"code":"…","message":"…"}}`
and the same JSON in text content. HTTP errors use that envelope. Errors also carry
`category`, `retry` and `next_action`: retry is `after_change`, `after_recovery`,
`reconcile` or `inspect`, a prerequisite rather than permission to replay a side
effect. Reconcile the existing receipt and live result before issuing a new
mutation; only changed/corrected actions get a new request ID. Schema rejections
occur before allocating a receipt and identify fields without echoing their
contents. Conditional fields, enums, numeric ranges and standard character limits
are validated from the advertised schema; `x-maxBytes` additionally specifies
and enforces UTF-8 byte limits. Messages are safe summaries. Backend errors retain a bounded diagnostic in
`details`: `stage`, `exit_code`, `stderr`, `timed_out`. Configured credentials,
baseline identifiers and the controller state directory are redacted. Node and
cleanup failures can include `node_id`, `cause` or `last_error`. Stable codes include `invalid_argument`,
`not_found`, `invalid_state`, `request_conflict`, `conflict`, `policy_denied`,
`limit_exceeded`, `resource_busy`, `backend_error`, `network_degraded`,
`cleanup_required`, `input_order`, `input_closed`, `invalid_cache`, `immutable`,
`quota_exceeded`, `invalid_path`, `unauthorized`, `expired`, `host_denied`,
`origin_denied`, `worker_unavailable`, `worker_instance_changed`, `storage_pressure`, `gui_conflict`,
`guest_not_ready`, `initialization_failed`, `preparation_cancelled`, `network_lease_expired`, `node_stopped`, `backend_timeout`,
`backend_cancelled`, `backend_protocol_error`, `node_unavailable`, `cleanup_timeout` and `router_unavailable`.
`endpoint_open` distinguishes `network_not_ready` (inspect the network observation,
then recover explicitly when appropriate) from `endpoint_limit` (128 active
endpoints per lab; closing an endpoint releases capacity). `resource_busy` means capacity such as ports or guest
session slots could not be obtained within the call budget.
`storage_pressure` covers unavailable or over-budget evidence storage at the
controller and the executor's separate 40 GiB free-space check for new sessions.
Nix worker rejections retain their original structured code and details, with
`boundary: nix_worker`, method and HTTP status. An unconfirmed response is an
execution observation failure requiring reconciliation of the existing task;
it is not evidence that the worker rejected or never accepted the request.

## Business waits and observation

Configure Streamable HTTP MCP clients with a single-call tool timeout of at least
**660 seconds** when using the default 600-second observation window, or pass a
smaller `wait_seconds` (`0..600`) per call.
Tools return structured JSON in SSE. Every 15 seconds the transport sends an SSE
comment, not an MCP notification, model-visible progress item or SQLite event.
Binary content uses the separate HTTP routes below.

Every mutating call returns `{operation, wait}`. `operation.state` describes the
dispatch; `wait.targets` describes the business outcome. Creation waits for lab
readiness or for Nix execution, evidence handoff and cleanup. `command_start`
defaults to `mode="finite"`, waiting for exit, process-group termination and
output retention. Explicit `service` or `interactive` mode waits for a confirmed
start. Check application readiness with a separate probe. Finish/cancel/cleanup
waits for resource release or a new actionable fault.
`command_input` waits for durable guest delivery. Power operations wait for the
requested power state; start/reboot/reset/resume also wait for guest readiness by
default. Reboot/reset require a new boot identity. `wait_until="power_state"`
selects the narrower power observation. A later power operation supersedes an
earlier pending one. Other mutations wait for their durable receipt to resolve.

For `command_start`, follow the dispatch receipt first.

- `pending` reserves `operation.target_id` before a command is observable.
  Repeat `command_start` with the original `request_id` and business parameters,
  adjusting only `wait_seconds`, to observe both dispatch and the command.
  Alternatively, pass `wait.continue` as `targets` to `wait`. An operation target
  waits only for dispatch. Read its receipt in the target summary or via
  `operation_get`, then follow the command separately.
- `succeeded` supplies `operation.result.id` for `command_get`, `command_read`,
  `command_input`, `command_cancel` and `wait`. Wait for command `complete`
  in finite mode or `started` in service and interactive modes.
- `failed` supplies the dispatch error. For `uncertain`, inspect the original
  receipt and reconcile its reserved target against `command_list` and observed
  command state before any new side effect.

Each call observes for at most **600 seconds** by default (`wait_seconds` in `0..600` on `lab_create`, `nix_job_create`, `command_start` and `wait`), including dispatch time. `wait_seconds: 0` returns immediately after durable admission or a single target snapshot with populated `continue` cursors. Early
completion returns immediately. Expiry returns `wait.reason="timeout"` and current
summaries; it is not execution failure. Pass the returned `continue` array to
`wait({targets: …})`. A 15-minute job normally needs the initial ten-minute call
and one five-minute continuation. Waiting and ordinary controls do not extend
execution deadlines.

A target is `{kind,id,condition,seen_revision}`. Kinds are `lab`, `nix_job`,
`command`, `operation`, `upload`; conditions are `ready` (execution), `started`
(command), `complete`, `cleaned` (lab), `resources_released`/`evidence_complete` (Nix job), `changed`, or `output` (execution
or command), and `input_delivered`/`input_written` (command, with `sequence`). Inapplicable conditions are rejected. Up to 64 targets can be
observed together. Return when any target satisfies its condition or reports a
new failure/intervention state; include every target's summary, revision,
`satisfied` and `attention`. Reusing `continue` acknowledges the observed failure.
Ordinary revisions ignore transport heartbeats, healthy sampling and byte growth;
explicit `output` waits use byte `offset` and, for commands, `stream`. A missing
target returns `unavailable` and is excluded from `continue`; other targets remain
observable. State changes and their revisions commit in the same transaction.
Upload `changed` tracks the binding and state, then the owning execution's
terminal revisions so cleanup and evidence handoff can wake observers.
Lab revisions track confirmed network policy changes independently of renewals.

HTTP disconnect, tool timeout and MCP cancellation stop only that observation.
Accepted dispatch and execution belong to the service. Use `command_cancel`,
`nix_job_cancel`, `lab_cancel` or `lab_finish` to stop business execution. Native
input with an unconfirmed dispatch becomes `uncertain` and is never replayed
automatically. Retrying the identical `request_id` retrieves its receipt.

## Tools

`tools/list` supplies exact JSON schemas. Fields below are in addition to
`request_id` for mutations. Resource IDs are sufficient to address their owner:
node and command tools do not require a second lab ID. Shared log/event/deletion
tools use `execution_id`, equal to the lab or Nix job ID. No public tool accepts a
host executable, directory, VM UUID or raw backend option.

| Tool                                                | Parameters and result                                                                                                                                                                                         |
| --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `service_get`                                       | No parameters; protocol, build, backend availability, admission, active execution and effective limits                                                                                                        |
| `template_list`                                     | Optional alias `cursor`, `limit` (50 default, 200 maximum); sorted template resources, media/camera aliases and configured fingerprint                                                                        |
| `service_observe`                                   | Optional `seconds` (1..240, default 30); bounded host/controller samples and call timings                                                                                                                     |
| `lab_create`                                        | `nodes`, optional ready `upload_ids`, `lan`, `dhcp`, `egress` (`host` or `host-real`), `internet`, `timeout_seconds`, `wait_seconds` (`0..600`); queued lab, waits for readiness                              |
| `nix_job_create`                                    | Ready `upload_id`, optional `timeout_seconds`, `wait_seconds` (`0..600`); derivation/system come from its manifest, waits for result, resource release and evidence                                           |
| `lab_list`, `nix_job_list`                          | Optional sequence `cursor`, `limit`, `phase` (`active` default, `all`, `queued`, `preparing`, `running`, `ended`)                                                                                             |
| `lab_get`, `lab_inspect`                            | `lab_id`; compact summary or node inventory, fixed `egress`, `internet`, network state and resource ledger                                                                                                    |
| `nix_job_get`                                       | `execution_id`; result, resources, evidence and observed worker execution                                                                                                                                     |
| `lab_finish`                                        | `lab_id`, `conclusion`, `summary`; record the caller's conclusion and await cleanup                                                                                                                           |
| `lab_cancel`, `lab_cleanup`                         | `lab_id`; cancel or retry cleanup and await resource release                                                                                                                                                  |
| `nix_job_cancel`                                    | `execution_id`; cancel and await resource release                                                                                                                                                             |
| `execution_recover`                                 | `execution_id`, `scope` (`resources` or `evidence`); recover the original lab or Nix job and await that boundary                                                                                              |
| `lab_extend`, `nix_job_extend`                      | `lab_id` or `execution_id`, positive `seconds`, `reason` (1..1024 bytes)                                                                                                                                      |
| `execution_delete`                                  | `execution_id` deletes a settled execution or discards blocked Nix evidence after resource release. Pins and live receipts remain.                                                                            |
| `execution_events`, `execution_log`                 | `execution_id`; event `cursor`/`limit` or byte `offset`/`limit` (maximum `65536` bytes). Logs return base64 `data`, `next_offset` and `eof`.                                                                  |
| `operation_get`                                     | `operation_id`; compact durable receipt                                                                                                                                                                       |
| `wait`                                              | `targets`, optional `wait_seconds` (`0..600`); business observation described above                                                                                                                           |
| `node_get`                                          | `node_id`; power, expected transition, preparation, health and capabilities                                                                                                                                   |
| `lab_diagnose`                                      | `lab_id`, optional `node_ids`; bounded diagnostic manifest and evidence IDs                                                                                                                                   |
| `node_exec`                                         | `node_id`, absolute guest `argv`, optional `expected_exit_codes`, `cwd`, `env`, `timeout_seconds` (10 default, 30 maximum); direct Guest Control                                                              |
| `command_start`                                     | `node_id`, `argv`, optional `expected_exit_codes`, `mode` (`finite`, `service`, `interactive`), `context` (`service`, Windows `desktop`), absolute `cwd`, `env`, `timeout_seconds`, `wait_seconds` (`0..600`) |
| `command_list`                                      | `lab_id`, optional `cursor`, `limit`; command summaries                                                                                                                                                       |
| `command_get`, `command_details`                    | `command_id`; compact status or argv/cwd/environment                                                                                                                                                          |
| `command_read`                                      | `command_id`, `stream` (`stdout`/`stderr`), optional byte `offset`, `limit`; base64 output                                                                                                                    |
| `command_input`                                     | `command_id`, `sequence`, optional UTF-8 `data`, `eof`; persist and deliver stdin                                                                                                                             |
| `command_input_read`                                | `command_id`, optional `sequence`, byte `offset`, `byte_limit`; bounded retained stdin                                                                                                                        |
| `command_cancel`                                    | `command_id`; cancel the supervised process group and await completion                                                                                                                                        |
| `upload_create`                                     | `kind` (`file`/`cache`); independent input and scoped manifest/object upload URL                                                                                                                              |
| `upload_get`, `upload_delete`                       | `upload_id`; fresh capability, status and retention, or cancel writes and delete an unbound upload                                                                                                            |
| `upload_list`                                       | Optional `lab_id`, `cursor`, `limit`; upload summaries                                                                                                                                                        |
| `upload_objects`                                    | `upload_id`, optional object-name `cursor`, `limit`, `missing`; declared sizes/hashes and publication state                                                                                                   |
| `guest_file_put`                                    | `node_id`, ready `upload_id`, absolute guest `path`; bind to one lab and deliver                                                                                                                              |
| `guest_file_get`                                    | `node_id`, absolute guest `path`; guest-created tar evidence                                                                                                                                                  |
| `node_control`                                      | `node_id`, `action` (start/shutdown/reboot/poweroff/pause/resume/reset), optional `wait_until` (`ready` default, `power_state`)                                                                               |
| `network_set`                                       | `lab_id`, optional `internet`, `dhcp`, `nodes: [{node_id, ipv4}]`; receipt reports `guest_network_refresh_required`. Read `lab_inspect` for the effective policy                                              |
| `network_recover`                                   | `lab_id`; validate router, protection and ports, then restore networking. The receipt reports `guest_network_refresh_required`. Read `lab_inspect` for the effective policy                                   |
| `node_network_link`                                 | `node_id`, `enabled`; connect/disconnect the lab NIC                                                                                                                                                          |
| `lab_gui_set`                                       | `lab_id`, `max_guest_resolution` (`any`/`auto`); global policy restored during cleanup                                                                                                                        |
| `endpoint_open`                                     | `node_id`, `protocol` (`tcp`/`udp`), `port`; endpoint ID and allocated host port                                                                                                                              |
| `endpoint_list`, `endpoint_close`                   | `lab_id` with optional `cursor`/`limit`, or `endpoint_id` to revoke                                                                                                                                           |
| `node_screenshot`                                   | `node_id`, optional `screen`; PNG evidence                                                                                                                                                                    |
| `node_display`                                      | `node_id`, optional `width`, `height`, `screen`, `auto_resize`; size pair or resize policy                                                                                                                    |
| `node_input`                                        | `node_id`, `action` (move/click/drag/scroll/release/scancodes); screen, coordinates, button, wheel, relative mode or hex scancodes                                                                            |
| `node_media`                                        | `node_id`, `device` (camera/audio_input/audio_output), `enabled`, configured camera alias when applicable                                                                                                     |
| `capture_start`                                     | `node_id`, `kind` (`video`/`nic`/`metrics`); capture ID                                                                                                                                                       |
| `capture_list`, `capture_get`, `capture_stop`       | `lab_id` with optional `cursor`/`limit`, or `capture_id` for status/stop and evidence collection                                                                                                              |
| `evidence_list`                                     | Optional `execution_id`, `cursor`, `limit`; independent retained evidence metadata                                                                                                                            |
| `evidence_get`                                      | `evidence_id`; provenance and a fresh scoped download URL                                                                                                                                                     |
| `evidence_pin`, `evidence_unpin`, `evidence_delete` | `evidence_id`; retain until unpin, or delete unpinned evidence after confirmed cleanup                                                                                                                        |

A node has `name`, `template`, optional `ipv4`, `cpus`, `memory_mib`, `gui` and
`media` (`camera` alias string, plus booleans `audio_input`, `audio_output`, `accelerate_3d`). Names
are lowercase DNS labels beginning with a letter, up to 31 characters. One lab
has 0–64 test nodes, capped further by subnet address capacity; its router uses the
first host address. Node names, MACs and IPv4 addresses must be unique. Network
and broadcast addresses are unavailable. Media defaults off even if policy permits
it. Set `media.camera` to an allowed template camera alias to attach a camera at boot; runtime `node_media(device="camera", enabled=true, camera="…")` operations also take an allowed alias. 3D is selected before boot. Router IDs are not exposed as test-node targets.

An explicit `nodes: []` creates only the router, using `virtualbox.router.iso` without any
registered templates. This supports boot and dynamic policy checks before guest
baselines are prepared. Missing or null `nodes` is rejected. Router-only labs do
not change the global GUI policy. Client DHCP, LAN forwarding and published
services require test nodes.

List limits default to 50 and cap at 200; log windows default to/cap at 65536 bytes.
Stdin starts at sequence 0 and accepts no new input after EOF. Each UTF-8 packet
is at most 64 KiB, with at most 4096 packets and 64 MiB per command, including EOF.
Larger inputs use file uploads. `stdin.next_sequence` is the controller's durable
acceptance cursor; `delivered_sequence` is durable guest delivery;
`written_sequence` confirms writing to the child process's OS pipe. Each cursor
names the next sequence at that boundary. Application consumption requires an
application-level assertion. EOF can be delivered before the child drains the pipe.

Bodies are immutable files; SQLite stores sequence, length, checksum, EOF and
progress with the state revision. `command_input` waits for delivery; explicit
`wait` condition `input_written` with a packet's `sequence` waits for the pipe.
The outbox retries unconfirmed delivery, and the guest accepts identical sequence
retransmissions, including after exit. `command_input_read` returns base64 byte
windows with continuation coordinates; `command_details` reads only the spec.
Status changes do not rewrite payloads or load historical stdin into memory.
Command logs cap at 64 MiB per stream; the process continues after that limit.
VBox diagnostic logs cap at 1 MiB per collection (retaining the first 256 KiB boot header, an omission marker, and the trailing 768 KiB crash window with `truncated: true` and manifest item `state: "partial"` when larger) and are collected at termination when available. Captures use the first NIC or display. Metrics retain the latest 3600 one-second
samples. Video caps at 1 GiB. A lab may have at most 128 active endpoints; closed history does not consume this limit. Guest archives remain opaque on the host.

## Lifecycle and recovery

`lab_list` defaults to tasks that are executing, queued or still require cleanup.
It projects identity, timing, phase, result classification, resource counts,
activity counts and extension reason/deadline, without command inputs, artifacts,
logs or conclusion text. `lab_get` is also compact; `lab_inspect` exposes the
resource ledger; command, endpoint, capture, upload and evidence histories have
separate SQL keyset readers. Sequence cursors remain usable after older rows expire.
Empty items mean no further matching records at observation time; start a fresh
scan to observe changing phases. Completed commands and stopped captures leave
live memory even while their lab remains active.

`lab_get`, `nix_job_get`, execution wait summaries and the client result file use
the same typed execution projection. List items omit conclusion text and error
detail. Execution fields include:

- `phase`: `queued`, `preparing`, `running`, `ended`. Queued tasks include
  `waiting_reason` and `queue` with position and blocking task ID. Reasons include
  `executor_occupied`, `cleanup_pending`, `cleanup_blocked`, `earlier_submission`,
  `admission_pending`, and backend-specific unavailability. Queue projections
  reflect current state; mutation receipts remain historical snapshots.
- `result`: null until execution ends, then `termination` (`finished`, `failed`,
  `cancelled`, `timed_out`, `interrupted`), `conclusion`, `summary`, `reason`, `error`.
  Lab conclusions come from `lab_finish`; Nix conclusions come from the recovered
  driver receipt, independently of the Nix client process exit.
- `cleanup`: `state` (`pending`, `running`, `complete`, `blocked`), `errors` and
  resource counts. `lab_inspect.cleanup` includes resource records containing `id`, `name`, `state`, `steps`. Resource state is
  `planned`, `allocated` (creation intent may still be in progress),
  `unallocated`, `released` or `release_failed`. Each step records
  state, attempt count, update time and any error. Task events carry phase, result
  and cleanup state at the event time.
- `collection`: capture quality (`idle`, `pending`, `collecting`, `complete`,
  `partial`, `unavailable`) and event counts. `evidence` describes indexing and
  publication; completion can include honestly reported partial capture.

One continuous test batch occupies the scheduler until resource cleanup is
confirmed. Prepare inputs locally, collect bounded evidence, finish/cancel and
confirm resource release before the next executor batch. An administrator blocker
requires a concrete report with retained ownership evidence; independent local
edits, analysis and reporting can continue. Queued abandonment uses
`lab_cancel`; no VM deletion is needed for `unallocated` resources. Activity
counts cover supervised commands, open endpoints and captures; detached guest
services are not inferred from these counts. Empty counts and HTTP disconnects
do not trigger task destruction. `lab_extend` records the continued-work reason
and new deadline in `hold`; independent node startup budgets remain unchanged.

An offline worker prevents fresh storage accounting; new labs, Nix jobs, uploads
and queued starts pause while existing controls and recovery remain usable.
Unsubmitted jobs have `resources.state: unallocated`. Once dispatch may have
occurred, the worker and executor reconcile the original durable identity.

Nix job status separates these fields:

| Field             | States and completion                                                                                                                      |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `result`          | The ended test's termination, conclusion and error; cancellation/deadline remain distinct from a later observed client result.             |
| `resources.state` | `unallocated`, `owned`, `releasing`, `released`, `blocked`; only `unallocated` or `released` frees an ended job's execution slot.          |
| `evidence.state`  | `pending`, `collecting`, `transferring`, `complete`, `blocked`; attempts, timestamps, retry time and structured errors accompany progress. |

`execution` retains the observed Nix client stage (`session`, `import`, `validate`,
`build`), wait source, actual exit code or signal, error and finish time. Its
`resources` and `evidence` fields project the same current lifecycle state as
their top-level counterparts. A failed
evidence attempt cannot change a successful build result. A client exit cannot
prove daemon/QEMU release. The executor closes each task's Unix admission endpoint,
interrupts its private daemons, waits the default 30s grace, then uses `cgroup.kill`.
Release requires a sealed cgroup with `populated=0` and confirmed worker client
exit. The default resource budget is five minutes, including the grace period.
Known groups remain monitored after a blocked observation; later confirmed release
updates the same job. Missing or mismatched ownership requires administrator action.

The FIFO slot is independent of evidence. Collection and handoff run outside
admission/control locks, with at most two controller transfers at once. Each attempt
uses `tasks.evidence_timeout` (default 5m); transient failures have three total
attempts with 1s/5s delays. Other failures retain an actionable blocker. Worker
copies and GC roots survive until durable controller publication and manifest
acknowledgement. Partial verified copies are reused on retry. TTL and pressure
reclamation protect pending evidence. Explicit deletion can discard blocked Nix
evidence after resource release when collection and transfer are idle. The
worker confirms removal of its copies and the executor's retained directory
before the controller deletes bound inputs and the execution.

The submission adapter preserves the consuming project's locked driver, node
configuration and script checks. It binds `vmTestRunID` to the manifest's
`test_run_id` and declares adapter version 1. `driver-result.json` records driver
initialization, script entry/outcome, global timeout and collection status.
`execution.test` projects that receipt. `test_started` is true or false when
observed, and null when no driver receipt or pre-driver failure establishes it.
Failure during session setup, import or derivation validation establishes
`not_started`; a build failure without driver evidence
leaves the test outcome `unconfirmed`. Process status retains the actual client
exit independently. Recovery can establish the assertion conclusion after an
interrupted observation while preserving its recorded termination.

After the driver runs, `adapter.nix` requires `upgrade-result.json` for targets
with `rawCheck` or `upgradeWarnings`. It also validates the file whenever present
on an ordinary target. The file must be regular and cannot be a symlink. Its
JSON object has exactly five fields.

| Field      | Requirement                                                        |
| ---------- | ------------------------------------------------------------------ |
| `version`  | Integer `1`                                                        |
| `mode`     | `"upgrade"`                                                        |
| `job`      | Nonblank string                                                    |
| `required` | `"passed"`                                                         |
| `warnings` | Array of nonblank strings, each in `upgradeWarnings` when declared |

A strict target has a `rawCheck` with a different `drvPath` and requires
`warnings == []`. The `.upgrade` target can report permitted warnings, including
when its `rawCheck` has the same `drvPath`. Validation failure appends the reason
to `driver-error.log`, prints it to stderr and fails the build before output
publication. The adapter atomically changes `passed` or `unconfirmed` to
`failed` in a regular `driver-result.json`, preserving the other fields so
the worker recovers the failed conclusion from `keep-failed` evidence.

Before driver cleanup, one collector shares 30 seconds across nodes and records each
result as it arrives. `driver-diagnostics.json` reports each node's state. Running
nodes also have screenshot and guest items. The guest item is `unavailable` during
startup or without a connected shell backdoor (such as on raw disk images).
Connected guest commands use the remaining budget. At the deadline, unfinished
items are `unavailable` and `unfinished_nodes` counts node threads still running.
Collection quality is independent of the test outcome. The collector retains
available screenshots, guest journals/state, original output and driver error
details. The original driver still owns test execution and shutdown. Successful
output roots and sealed failed-build evidence both participate in indexing;
worker restart can recover successful outputs from the original Nix GC-root links.

`execution_recover(request_id, execution_id, scope)` accepts `resources` or
`evidence` for an ended lab or Nix job. Resource recovery reuses recorded ownership;
evidence recovery reuses captured files, outputs and manifests. For VirtualBox,
publication recovery preserves the sealed diagnostic event. For Nix, it preserves
the original build and session. `lab_cleanup` also addresses VirtualBox resource cleanup. Repeated requests preserve
receipt identity. Nix waits accept `resources_released`, `evidence_complete` and
`complete`; `complete` remains active until execution ends, resources are released,
and evidence indexing/handoff completes (or returns early if resource release or
evidence handoff enters `blocked`). Manual blockers return `attention`, `manual_intervention: true` and no
automatic continuation for that target. Other targets remain observable. Errors
retain stage, job/worker/session identity, observed time, cause, retry disposition,
required actor and next action. Operating-system causes use `system_error` with
the errno number and, when available, the filesystem operation or syscall name.
These diagnostics omit host paths and arbitrary error text.

The root executor accepts authenticated Unix `POST /call` requests containing
`{method,params}`. Methods are `describe`, `create`, `status`, `stop`, `extend`,
`evidence_list`, `evidence_release`;
params bind `worker_instance`, `task_id`, optional `session_id`, absolute UTC
`deadline` and a fixed stop `reason`. Evidence inventory also accepts a numeric
`cursor`. `GET /evidence` streams an opaque `artifact_id` bound to the same
worker/task/session. Inventory is sealed only after resource release; it includes
ordinary files under the adapter evidence directory, excluding links and special
files. Release follows durable handoff acknowledgement or explicit deletion of
blocked evidence. Unknown fields are rejected. Peer identity
must be root or the configured worker UID; daemon streams accept only the worker
UID. Responses are session snapshots or `{error:{code,message,details,...}}`.
No RPC accepts executable paths, environment, PIDs, cgroup paths or sudo commands.
The three services share one YAML file. Explicit sudo startup authorizes the
build and its `executor` configuration; the executor reads that policy once.
The configured worker UID, executable, grace period and release budget stay fixed
until restart. Executor state lives at `/var/lib/vm-test-nix-executor` and its
control socket is `/run/vm-test-nix-executor/control.sock`. These fixed paths
remain under root control independently of configuration-file ownership.
`just nix-executor` sets `MemoryHigh=60%`, `MemoryMax=75%`, `CPUWeight=40` and
`TasksMax=16384` on the service cgroup shared by the supervisor and its sessions.

For a new worker/task identity, executor `create` requires at least 40 GiB of
available space on each filesystem backing the state directory and `/nix/store`.
Low space or a failed measurement returns `storage_pressure` before writing
a session receipt or creating the build directory or cgroup. A repeated
`create` for a recorded identity returns its existing receipt. Space checks
do not gate `describe`, `status`, `extend`, `stop`, `evidence_list` or
`evidence_release`. Stopping an unknown task still seals it as `never_admitted`.

Session intent is durable before process creation. Deadlines are persisted at the
executor, extend monotonically within 24h, and never reopen a stopped session.
The dedicated daemon uses the local shared store with forced-untrusted clients;
it never forwards builds to the shared daemon. Session records bind boot,
service invocation, cgroup inode and both storage identities. Restart recovers
these records; a replaced database supplies no proof about an old session.

Deadlines start when execution begins, default to one hour and allow explicit
extension up to 24 hours total. `tasks` configures these limits and a cleanup budget
(default 5 minutes). Node operations do not reset task deadlines. Cleanup starts by
closing published entries and cancelling in-flight calls, then collects bounded
evidence and deletes registered resources. Evidence uses at most 30 seconds and
one third of the remaining cleanup budget. Node deletions run independently, with
up to three attempts and at most 30 seconds per attempt. Ownership conflicts stop
that resource's retry. Each step exposes start time, deadline, attempts and error.
After power-off, deletion waits for the SDK's distinct `session_unlock` boundary,
then rechecks VM ownership and power state before detaching media and unregistering.
It does not kill the GUI session owner to force release. Unknown or stalled unlock
retains a blocked cleanup with the last observed session state. Partial progress is persisted; `lab_cleanup` can retry the
remaining VirtualBox resources with a new request ID. Cleanup failure keeps the
scheduler occupied. Restart interrupts active tasks and resumes registered cleanup;
a result already recorded remains unchanged.

### Node observations and command results

`node_get` returns observed VM `state`, `preparation` (`pending`, `creating`, `starting`,
`guest_control`, `initializing`, `ready`, `failed`, `cancelled`), `expected` power transition,
`health` and `capabilities`. Health separates `virtualbox`, `guest_control` and
`commands`. Observations contain `state`, `checked`, `last_success`, `failure_since`,
consecutive `failures`/`successes` and `error`. An absent observation is `unknown`;
other states are `available`, `suspect`, `unavailable` and `expected`.

The router becomes ready first, followed by DHCP/DNS and host protection. Test
nodes then enter preparation in `lab_create.nodes` order. Administrator setting
`virtualbox.startup_parallelism` defaults to 1 and accepts 1..64; `service_get.limits`
exposes its effective value as `startup_parallelism`. Each slot covers cloning,
configuration, boot and guest readiness. A slot opens when its node is ready.
This limit applies to lab initialization; callers control the concurrency of
explicit runtime power operations.

Preparation records its start, current stage start, independent startup deadline,
last update and error. Waiting nodes remain `pending`, with no start/deadline or
resource intent. Their startup budget begins at dispatch; the lab deadline begins
when it acquires the shared execution slot. The public task's `router` supplies
the router's preparation and health without making it a test-command target.
The first preparation failure, cancellation or lab deadline stops further
dispatch and cancels in-progress preparations. The initiating failure retains
its node, stage, elapsed time and budget; cancelled peers retain that cause.
Unstarted nodes become `cancelled` with resources `unallocated`. Allocated
resources follow the lab cleanup boundary before the shared slot is released.
During preparation, probes begin two seconds apart and back off with bounded
jitter to at most 30 seconds while the stage remains unchanged. Advancing to a
new stage resets the delay. The router and client nodes expose this schedule in
`polling`; readiness or failure clears it. Waiting never extends the startup
deadline or delays cancellation.

Node `planned_ipv4` is the requested reservation. `network_observation` contains
guest-observed interface names, MACs, link state, address prefixes and observation
time. Its state is `observed`, `partial`, `unavailable` or `unknown` (no compatible
guest observation received). Missing data is not an empty successful observation.
These fields do not prove DHCP origin, DNS, route reachability or application bind
success. Assert those boundaries in the test. The router applies DHCP/DNS and
host-protection policy before starting clients, independently of slow peer readiness.

A probe has a 10-second total deadline and normally runs every 5 seconds without
overlapping another probe of the same node. Failures use exponential retry delay
with bounded jitter, capped at 30 seconds. Node and command `polling` report the
next attempt, interval and reason. Quiet commands gradually poll every 5 seconds;
changed state, acknowledged input or new output returns to a 1-second interval.
When a node's channel is unavailable or intentionally stopped, its recovery probe
owns reconciliation; individual command polls wait for that channel. Output
collection deadlines still expire during an outage. Three actual failures sustained for
`virtualbox.unavailable_after` (default 30 seconds) mark the capability unavailable;
local capacity waits do not count as backend failures. Two successful observations
recover it. Explicit unexpected VM termination or a failed initialization unit is
reported immediately. Intentional pause/shutdown and bounded restart transitions
have expected states. Running faults collect evidence and retain the lab, including
healthy nodes. They do not recreate/restart it. A responsive guest can continue initializing up to the startup deadline. Once
Guest Control is established, sustained control loss or an unresponsive command
service uses the shorter unavailability budget. Initialization failure ends the
whole lab and cleans it after bounded evidence collection; a new run requires a
new `lab_create` request.

Guest Control has four local slots per VM. Every completed VBoxManage invocation
with a confirmed reaped host PID enters a bounded release ledger. Before admitting
more calls after four unconfirmed invocations, the controller inspects sessions
through the native C API, without opening another guest session. Concurrent
completion can leave at most seven ledger entries. Matching requires the exact
invocation name (PID, clone UUID and operation), configured user, task-owned VM
configuration and a presently absent host PID. A live/reused PID, a foreign user
or an unmatched session is retained. The same SDK session object is closed and
its absence is verified. No wildcard or global session close is used.

Node `guest_sessions` reports observation/attempt times, nullable before/after
counts, matching and close results, HRESULT on failure, unconfirmed and in-flight invocations
and actual SDK runtime version. Failed observation preserves previously observed
counts with their timestamp; no initial observation has null counts. Reconciliation
uses three seconds and retries release failures no faster than every five seconds.
Unconfirmed release, 24 observed sessions or increasing unattributed sessions block
new calls with `resource_busy`. When an in-flight invocation could explain a count
increase, `attribution_pending` is true: new calls wait within their own budget
for those invocations to finish, then reconcile their exact identities. The
unattributed baseline is established only when no invocation is in flight.
A forking executable wrapper or a changed session
naming convention is unverified until the observed identities can be reconciled;
it does not authorize closing unknown sessions. Resource release drops the local
VM slot and session ledger. These limits bound control traffic, not OS sleep or
application performance guarantees.

Guest Control is tested independently of the prepared command service. The live
probe must report this controller's `command_protocol`; a mismatch makes the
command capability unavailable. Version/hash identify the deployed build.
`guest.command_environment` describes supported contexts and defaults. Commands
default to `context=service`: Linux root or Windows LocalSystem. Windows desktop
work explicitly requests `desktop`; an unavailable logged-in administrator token
is a terminal startup rejection without a process exit code. Linux desktop
fixtures select their own user and session explicitly. No context uses a login
shell. The default cwd is the selected account's home. Linux sets HOME, USER,
LOGNAME and PATH per command, retaining other system-manager service variables.
Windows inherits the selected token's environment. Explicit env overrides win;
Windows names are case-insensitive and duplicate case variants are rejected.
`execution` records the actual context, account identity, cwd and explicitly
configured variable names without their values. This metadata is evidence about
process setup, not application success. `node_exec` instead inherits Guest Control
defaults and is a bounded diagnostic escape hatch.

Command polling retains the last confirmed execution state and a
separate `observation`. `command_cancel` persists `cancellation: requested` and
retries delivery until a final guest record or VM release. Delivery receipts do
not confirm termination. Commands expose `stage`, `final`, timestamps, optional
actual `exit_code`, `exit_signal`, `termination` and `output` independently.
On Linux, a signal exit has `exit_signal` (for example `SIGKILL`) and no
`exit_code`; `core_dumped` records the kernel's core-dump status when true.
An ordinary Linux exit or Windows process exit retains its actual numeric code.
A final state is
`exited`, `cancelled`, `timed_out`, `failed` or `uncertain`; a nonzero exit is still
`exited`. `termination` records reason, request time, known delivery, process exit,
process-group stop, confirmation source and phase error. Unknown delivery is absent.
`output` reports complete/incomplete drainage, byte counts, truncation flags and
SHA-256 of each completely drained stream. An output failure preserves an
independently observed exit code.

Submission leaves a command `starting` until a guest record confirms execution.
An absent first record is `observation.state: pending`, without a failure count,
until `status_deadline`: 30 seconds after the submission attempt returns, within
the total 120-second submission plus 30-second observation budget. Missing status
after that deadline reports `command_status_missing` and `uncertain` execution;
it does not invent an exit or stop reconciliation. A previously observed record
disappearing reports `command_status_lost`. A later valid record can resolve the
uncertainty. Linux boot/process start identity and Windows process creation time
distinguish an ended supervisor from a live process or a reused PID. An unreadable
identity is unknown, not evidence of death. Confirmed supervisor loss preserves
the last exit evidence and reports a final `uncertain` record; reconciliation
write failure is returned explicitly by the reader.

Each poll returns status and at most 256 KiB from each output stream in one Guest
Control call. Chunks carry base64 bytes, byte offsets and SHA-256; the controller
verifies and appends them, checking replayed prefixes after interrupted writes.
Streams retain at most 64 MiB each. Execution `final` and `retained_output` are
independent: each retained stream is `pending`, `collecting`, `complete` or
`incomplete`, with confirmed bytes and any failure. Final collection has a visible
60-second deadline; catch-up performs at most 16 reads in a 10-second poll budget.
A complete stream matches the supervisor's final size and SHA-256. A missing,
changed, truncated or unconfirmed stream never becomes complete merely because
the current bytes ended. Task release bounds evidence collection and marks any
unfinished stream incomplete without changing the execution result.

`command_read` returns `encoding: base64`, the requested byte `offset`,
`next_offset`, `at_end` of currently retained bytes, `retained` state and
`execution_final`. Its `eof` is true only at the end of a completely retained
stream. During execution an empty read can have `at_end: true, eof: false`.
Offsets remain byte offsets for binary, Unicode and invalid UTF-8 output.
Read both streams until complete or explicitly incomplete before accepting an
assertion that depends on their contents.

Guest startup has a 30-second budget. Termination and exit confirmation each have
five seconds; output and input settlement each have two seconds. These budgets
apply after the command's own deadline/cancellation and do not extend the task's
lease. Adapters which fail to confirm a phase produce a final `uncertain` result.
Late startup is disposed of by its owner. Windows uses finite process waits and
checks Job active-process counts; inherited output handles have a separate drain
deadline. The owning Windows service and identity-aware reader reconcile a
supervisor that ended without a final record, preserving any previously observed exit code. Status replacement
retries sharing conflicts for at most 500 ms and reports write failure.

VM deletion records `release: {source: "vm_deleted", time: …}` separately. When no
final guest result was observed, the execution remains `uncertain` with no invented
exit code; cleanup does not replace it with `cancelled`. A final result and its
failure details survive resource release. Final uncertainty remains a test failure
or an inconclusive assertion to resolve, not successful command execution.

### Diagnostics and direct guest execution

`service_observe` describes the passive monitor and selects a recent window: one sample every two seconds, at most
120 samples and 512 completed calls. Ring eviction is explicit in the window's
truncation flags. A window with no samples is `no_data`; each metric separately
reports `observed`, `unavailable` or `unsupported`. Samples include collection
time/bytes, timer delay, aggregate CPU counters, runnable threads, CPU/memory/I/O
pressure, and the controller's visible cgroup v2 quota/throttling counters and
ancestors (at most 16). Missing counters are absent, not zero. Counter deltas require
matching cgroup identity and monotonic values. The visible cgroup mount may exclude
outer limits; these observations do not describe the separate Nix worker's group.

Call records distinguish local capacity/mutex/dispatch wait from execution time.
Host process CPU times are present when the process runner provides them; omitted
times are unknown. Scopes distinguish queries, asynchronous operations, VirtualBox
and Guest Control. Nested calls overlap and must not be summed as independent work.
No arguments, environment, stdin, output contents or cgroup paths enter telemetry.
Host-call read bytes count captured stdout/stderr, not guest file-transfer volume.

Preparation, network, capability and cleanup faults retain 30 seconds before and
up to 30 seconds after the trigger in a `performance.json` artifact. Nearby faults
coalesce per task. Collection does not retain VMs or the scheduler; the pending
deadline is exposed as `lab_get.evidence_pending_until`. Service shutdown shortens
the after-window; explicit task purge discards pending evidence. Diagnostics also
include the available window around collection. These are observations for causal
analysis, not automatic CPU diagnoses. Sampling semantics follow Linux's
[PSI](https://docs.kernel.org/accounting/psi.html),
[cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) and
[/proc](https://docs.kernel.org/filesystems/proc.html) interfaces.

`lab_diagnose` uses a shared 30-second budget. Windows PowerShell collectors
receive up to 10 seconds per call to accommodate process startup; other items
receive up to 5 seconds. Every call also respects the remaining shared budget. Its
manifest lists each node's observation, selected VM metadata, available VBox log,
screenshot, initialization and service/kernel evidence. An item is `collected`,
`partial`, `unavailable` or `skipped`; successful items survive another item's
failure. Omitting `node_ids` includes the router; selecting nodes accepts ordinary
test-node IDs only. Preparation and running faults use the same collector.

`command_start` and `node_exec` accept `expected_exit_codes`, default `[0]`, with
1–64 unique unsigned 32-bit values. Command status retains the actual exit and an
`outcome`: expected/unexpected exit, timeout, cancellation, signal, failure or
unconfirmed termination. A direct exit reported only as a range remains
unconfirmed if an expected value lies in that range. Lab conclusions remain the
caller's assertion through `lab_finish`.

Unexpected command exits, unavailable nodes and execution end create durable
diagnostic events. Repeated observations share the same event identity. Capture
finishes within its shared budget before resource release; publication then
proceeds independently with at most two publishers. Each event retains its
collection outcome and sealed manifest. A blocked publication leaves captured
bytes available to `execution_recover`; resource retries preserve the final
capture. `collection` describes capture quality and `evidence` describes handoff.

The private router's COM1 feeds a receive-only collector over a task-owned Unix
socket. Other serial ports and all test-node serial ports remain disabled. The
collector starts before VM power-on and retains the first 1 MiB of console bytes
in private runtime storage, continuing to drain excess output. It does not
depend on Guest Additions, the supervisor or LAN readiness. `boot-console.log`
captures the router's primary console, including initrd and service output;
kernel messages also remain on its firmware framebuffer. Native GPU modesetting
is disabled for this headless appliance. The console artifact
is included in router diagnostics and termination evidence, with the same
artifact size/hash verification as other files. Its result reports collector
`state` (`listening`, `connected`, `disconnected`, `stopped` or `interrupted`),
`limit_bytes`, `retained_bytes`, `observed_bytes`, `truncated` and any collection
error. Unknown totals/truncation are null after controller restart; retained
bytes survive for recovery collection. Truncation, unknown coverage or a
collection error makes the manifest item `partial`. Empty output does not prove
that the guest booted. Resource cleanup stops the collector and removes its
socket; controller shutdown closes collectors without deleting retained bytes.

`node_exec` and screenshots are available during preparation and for surviving
resources of an ended, blocked task. Direct commands use configured credentials,
absolute guest executables and argv; they do not depend on the supervisor or lab
LAN. Timeouts include local capacity/lock waits. The receipt contains `state`,
`outcome`, `expected_exit_codes`, `termination`, `termination_confirmed`,
`timed_out`, the observed `exit_code` or `exit_code_min`, and `evidence_id`. Retrieve that
evidence through `evidence_get` to read `node-exec.json`: base64 `stdout` and
`stderr`, truncation flags, `backend_exit_code`, `exit_code` when known,
`exit_code_min` for a truncated large exit status, `termination`,
`termination_confirmed`, `state` and `error`. Stdout is bounded to 1 MiB, stderr
to 8 KiB. The stderr stream can include VBoxManage diagnostics.

A completed nonzero guest exit is a completed operation, separate from an
application assertion. VBoxManage maps guest exits 1..93 to host codes 33..125;
host code 126 confirms a guest exit of at least 94. Timeouts can leave termination
unconfirmed, in which case both result and receipt remain `uncertain`; retries
with the original request ID retrieve that receipt. These mappings follow
[VirtualBox's Guest Control implementation](https://github.com/VirtualBox/virtualbox/blob/main/src/VBox/Frontends/VBoxManage/VBoxManageGuestCtrl.cpp).
Use `command_start` for durable output, stdin and process-group supervision.

### Lab networking

`lab_create.egress` fixes DNS and outbound address handling for the lab.
`lab_create.internet` defaults to true. The router starts with ordinary WAN
access closed and applies host protections, DNS, reservations and a valid
lease before starting clients. `lab_inspect` shows the declared `egress` and
`internet` alongside the observed `network.state` and lease. During a change,
`pending` identifies the new declaration awaiting router confirmation. A failed
application keeps the declaration in `degraded` for explicit recovery. Only
`ready` confirms the new policy. A pending change cannot renew an expired lease.

| Egress           | Router upstream                                           | Visible destination policy                                     |
| ---------------- | --------------------------------------------------------- | -------------------------------------------------------------- |
| `host` (default) | VirtualBox NAT DNS at WAN +3, port 53                     | Public IPv4 and host-managed FakeIP TCP/UDP in `198.18.0.0/15` |
| `host-real`      | NAT gateway at WAN +2, port 5300 to host `127.0.0.1:5300` | Public IPv4 TCP/UDP only                                       |

Host addresses and `protected_cidrs` take priority over both policies.
The router blocks direct connections to WAN infrastructure, private networks
and other non-public ranges. Only router DNS uses the selected upstream.
FakeIP stays classified as non-public. In `host`, the host restores the
destination and applies its final access and routing rules. In `host-real`,
the router sees and filters the resolved IP. Connections to shared IPs may
lack enough information for host routing to identify a specific domain.

The WAN must be a canonical unicast IPv4 prefix of /27 or greater capacity,
disjoint from the LAN. The router takes WAN +15. dnsmasq uses `no-resolv`
and a single upstream without a public cache or fallback. Guest DNS to ordinary
public destinations over TCP/UDP 53 enters this path. LAN DNS services,
including `NAME.lab.test`, remain local. IPv6 remains LAN-only.

`network_set(internet=false)` stops upstream DNS and ordinary public access,
revokes ordinary connection state, and preserves LAN, local registrations,
DHCP and published TCP/UDP entries. Use a new request ID and `internet=true`
to resume the original policy. A different resolver policy requires a new lab.

Endpoint ports default to 20000–29999; each entry uses a public relay port and
a loopback NAT port. Up to 128 declared entries and 256 relay connections/UDP peers
per entry are supported. UDP peer mappings expire after 30 seconds idle.
Closing an entry withdraws its publication request. A failed release keeps its
ports reserved in `release_failed`. Recovery leaves it unpublished. Retry
`endpoint_close` with a new request ID to release the ports.

An egress lease defaults to 30 seconds (configurable 10–120 seconds). The
controller schedules heartbeats at one third of the lease duration, rounded
down to whole seconds, with a budget of up to ten seconds. `network.state`
is `pending`, `ready`, `suspect` or `degraded`; this describes policy observation,
independently of guest addresses. It includes the conservative `lease_expires`,
`policy_updated`, router node ID/boot fingerprint, and the last attempt's stage,
error, total budget, lock wait and execution duration. One heartbeat deadline
covers both waiting and execution. An ordinary renewal or policy change must
finish within the previous lease. The router checks that lease in the same
nftables transaction as the renewal. A timeout or occupied control channel can
remain `suspect` only while the unchanged, previously confirmed policy lease is
valid. Existing relays remain open in that window; a subsequent confirmation
returns to `ready`. If the router identity changes, the controller cannot apply
a policy or host-protection update, or the lease expires, the controller closes
relays and suspends entries. Once the router has confirmed its first policy,
`network_recover` can restore networking during node preparation or while
the lab is running. Degradation
and late-observation events retain the trigger and lease/identity evidence.
Source addresses may be rewritten.
Explicit recovery verifies router ownership, starts or resumes it when needed,
reinitializes its interfaces through Guest Control, then reapplies protection and
declared entries. Heartbeats never restart a router automatically or accept a changed router boot
identity. Lease expiry requires explicit recovery. Live ISO boot has closed egress
and entries; its retained seed reconstructs credentials after reboot. A lab's LAN
subnet cannot be changed. DHCP toggles/address registrations do not configure an
already running guest; use commands to renew or configure it.

`GUI/AutoresizeGuest` defaults false per clone. Global `GUI/MaxGuestResolution`
defaults any for a lab. The controller journals original/expected/pending values
before writes, restores the original on cleanup/restart, and holds cleanup on an
external-value conflict. There is no arbitrary extradata or generic VM-settings API.

## Submission client

`packages.x86_64-linux.vm-test-submit` builds independently and contains the
`vm-test-submit` executable, adapter and smoke module. `--config FILE` with `--test REF`
(or optional `--smoke-project DIR` for the bundled smoke module when `--test` is omitted)
uses a minimal YAML file with `endpoint` and `token`, prepares/uploads inputs,
submits, observes and downloads evidence. `--test REF --upload-id ID --upload-url
URL` prepares an existing upload and emits public `nix_job_create` arguments.
Optional repeatable `--override-input INPUT REF` overrides flake inputs for `--test` evaluation without modifying `flake.lock`, and optional `--apply EXPR` transforms the `--test` attribute before driver observation; both are recorded in `submission.json` (and `run.json` in automatic mode). Empty owner-matched `--work-dir` and
`--cache-dir` directories created with standard `mkdir` permissions (`0750`/`0755`/`0775`)
are tightened automatically to `0700`. Non-200 manifest and object upload responses
surface bounded structured `wire.Error` diagnostics without disclosing capability URLs.
`--timeout-seconds` applies to both forms. Exit codes are 0 for success, 1 for a
runtime/test outcome and 2 for usage/configuration errors. Stdout carries JSON;
stderr carries aggregate progress and the workspace location.

The private task workspace retains the evaluated derivation and run identity in
`submission.json`, a derivation GC root, preparation log and, in automatic mode,
`run.json`. An explicit `--smoke-project` must resolve to the recorded absolute
project path. Resume the same workspace to reconcile a lost submission response,
renew an expired unaccepted upload or retrieve the original execution. Checkout
changes do not reevaluate a saved submission. Acceptance is journaled before its
input GC root is released. A new test uses a new workspace/request identity.

The local export cache defaults to the user's cache directory with a 16 GiB
retained budget, configurable through `--cache-dir` and `--cache-bytes`. It reuses
exported dependencies and verified file digests, protects the active export and
prunes retained objects after use. The client obtains the missing-object inventory
and uploads four streams concurrently. Complete Nix output goes to `prepare.log`,
and Nix preparation failures include its path and trailing log lines in stderr.

Automatic evidence retrieval saves `evidence.json`, obtains fresh scoped URLs,
resumes partial files with HTTP ranges, verifies size/SHA-256 and publishes local
files atomically. `--evidence manifest` selects the inventory alone. The final
result includes a separate local `downloads` summary; remote evidence completion
and local retrieval remain independently observable.

## Binary transfers and retention

Capability URLs use `/files/CAPABILITY[/OBJECT]`. HMAC binds resource, read/write
right and expiry independently of the MCP token; Host/Origin checks still apply.
Capabilities last one hour. `upload_get` and `evidence_get` issue fresh URLs without
changing the resource or adding a mutation receipt. GET/HEAD support HTTP ranges.
PUT returns 200 after durable publication. Binary requests have a five-minute
budget including lock wait. Keep capabilities private.

Allocate an upload before acquiring an execution slot. PUT an immutable manifest
to `URL/manifest`, then PUT its named objects. The manifest is:

```json
{
  "upload_id": "ID",
  "objects": [{ "name": "blob", "size": 3, "sha256": "SHA256_HEX" }]
}
```

Cache manifests additionally bind `derivation`, `system` and `test_run_id`.
The upload byte sum is capped at 8 GiB. A manifest reserves bytes by digest
and size. Only verified bytes enter the shared SHA-256 index. The 16 GiB input
budget counts matching objects and live reservations once across uploads.
Cache metadata must pass the destination filename's size and format checks on
both upload and reuse. Active manifests protect their objects. Reclamation removes
unreferenced retained objects in age order before admitting more unique bytes. Sizes may be zero. Repeating an
identical manifest or object is safe; changed declarations or bytes conflict.
The upload becomes `ready` automatically after all declared objects are durably
published and verified. There is no finalize call. `upload_objects` pages declared
sizes/hashes and publication state; `missing=true` selects only missing objects.
A scoped `GET URL/missing?cursor=…` provides the same inventory. Object bodies
stream outside metadata locks, with four writers per upload and sixteen globally.
Per-digest serialization prevents duplicate concurrent physical copies. Indexed
publication updates one object and the remaining count; closure verification runs
once that count reaches zero.

`upload_get` reports ID, `execution_id` when bound, state, revision, byte
counts, `can_upload`, `uploading` and a fresh URL whose `expires` covers URL
access alone. The `retention` object also appears in `upload_list` and upload
wait summaries.

- `reason` identifies unbound idle time, ongoing writes, deletion, an active
  or settling execution, retained detail, or an unavailable owner.
- `eligible_at`, when known, is the normal collection threshold. It uses the
  configured idle period after last publication or the configured execution
  detail lifetime after terminal time. `pressure_reclaimable` marks details
  that can be reclaimed earlier under pressure.
- `delete_with` names the owning tool. `can_delete` reports its eligibility,
  `next_action` describes the current step and `delete_impact` explains scope.
  Recheck current state before deleting. A protected `upload_delete` receipt
  includes `error.details.upload_id`, `execution_id` and `retention`, plus
  `error.next_action` for the state at the time of that request.

Ready file inputs bind to one lab through `lab_create.upload_ids` or the first
`guest_file_put`. They can serve multiple nodes without duplicate retained host
copies. Nix inputs bind to one job and are released after verified import when
recovery no longer needs them. `upload_delete` cancels active writes to an
unbound upload, waits for them to settle and releases its reservation.
`lab_finish` records the conclusion, collects evidence and releases resources.
Complete lab inputs then follow the execution detail lifetime. After execution,
resource release and evidence handoff, `execution_delete` removes the summary,
all remaining bound inputs and unpinned details. Deleting a released Nix job
with blocked evidence also discards its unpublished copies. Shared content can remain
available for reuse until unreferenced objects are reclaimed.

File objects are named `blob`. Cache objects are `nix-cache-info`, Nix store hash
`.narinfo` files and relative `nar/*.nar[.xz|.bz2|.zst]` files. Narinfo is bounded
to 2 MiB; names, sizes, SHA-256, references and relative URLs are verified against
the complete declared closure. Nix verifies NAR content and signatures on import.
Each immutable file is synced before its index row commits. Interrupted uploads
and unreferenced publication files are reclaimable without changing accepted
objects. A manifest holds at most 100000 objects. File access uses directory
handles and rejects symlinks. Guest archives remain opaque on the host.

Top-level `state_dir` contains the fixed `controller/` and `nix-worker/` role
directories. Controller and worker run as the same ordinary account. Each role
owns its private 0700 directory, lock, SQLite database and files; directory
components must be real directories. The worker socket is
`<state_dir>/nix-worker/worker.sock`. `nix.enabled` defaults to false and selects
whether the controller uses the Nix backend; running the worker requires true.
Worker database
identity persists across restarts and is bound into accepted Nix jobs. A replacement
worker database cannot confirm that an old execution was never accepted.

Controller, worker and executor require matching state databases and guest protocol **2**. Initial
deployment starts from empty controller, worker and executor state directories; baselines and
the host Nix store remain independent. Update baseline guest executables through
[administrator preparation](preparation.md#service-supervision), and retain the state
directories across subsequent restarts and recovery.

One Go module separates VirtualBox and Nix domain repositories from shared
SQLite/file primitives. SQLite stores indexed state, identity and recovery facts:

| Records                      | Purpose and lifetime                                                                                  |
| ---------------------------- | ----------------------------------------------------------------------------------------------------- |
| Executions, lab/Nix state    | FIFO sequence, result and cleanup ownership; compact terminal summaries                               |
| Nodes and resource ledger    | Reconcile VM sessions, clones, network entries, captures and display policy                           |
| Commands and input rows      | Command state/spec reference; ordered stdin references and delivery progress                          |
| Operations                   | Request digest, typed receipt, target and dispatch stage/payload reference; independent expiry        |
| Uploads and declared objects | Ownership, reservation, expected size/hash and durable publication reference                          |
| Input objects                | Shared digest/size reservations, durable bytes and reclaimable references                             |
| Diagnostic events            | One collection/publication intent per command, node fault or execution end                            |
| Evidence                     | Independent provenance, size/hash, file reference, protection, pin and expiry                         |
| Events                       | Real state changes and faults; no healthy samples or wait history                                     |
| Worker jobs/files            | Execution intent/result, release and handoff confirmation; direct store references                    |
| Executor sessions            | Worker/task/session ownership, boot/invocation/cgroup identity, deadline and durable resource release |
| Store metadata               | Role and durable instance identity                                                                    |

Command bodies, stdin, logs and binary data are files. State changes update changed
entity rows, without rewriting histories or file inventories. Startup loads only
active/recovery objects; historical queries use bounded SQL readers. Healthy
samples remain in bounded memory. Pins retain reading metadata independently of
execution summaries and idempotency receipts.

| Data                                                                       | Default retention                               |
| -------------------------------------------------------------------------- | ----------------------------------------------- |
| Active execution, unresolved resources and evidence, recovery dependencies | Until resource release and evidence completion  |
| Successful execution details and bound lab inputs                          | 1 day after execution terminal time             |
| Other terminal details and bound lab inputs                                | 7 days after execution terminal time            |
| Compact execution summary                                                  | 30 days after its terminal time                 |
| Idempotency receipt                                                        | 30 days after the operation's own terminal time |
| Worker receipt                                                             | 30 days after handoff and local copy release    |
| Pinned evidence and reading metadata                                       | Until unpin                                     |
| Unbound inactive upload                                                    | 1 idle hour                                     |

Evidence has a **40 GiB budget** and **32 GiB reclamation low watermark**. It includes
controller, worker and executor retention, pinned/protected files and temporary copies; hard links count
once per inode within each role. An unavailable worker is unknown usage, not zero.
Pressure reclaims the oldest successful evidence before the oldest other evidence.
If protected content prevents meeting the budget, new labs/jobs/uploads and queued
starts pause. Existing execution, control, diagnosis and cleanup continue; admission
reopens after space recovery. Scans, worker accounting and reclamation run outside
the controller's shared control mutex. Input staging reserves **16 GiB total** and
at most **8 GiB per upload**; active dependencies are protected.

Nix inputs use a fresh test-run identity on the top-level derivation with substitution
disabled. The worker rejects fixed-output test roots and sandbox exceptions
anywhere in the recursive graph. Fixed outputs must be valid in the session
store after trusted substitution with local and remote builders disabled.
Other dependencies retain normal substitution. Renewing an expired upload
preserves that test run and derivation. Reliable import releases upload caches
when recovery no longer needs them. Worker evidence metadata is paged and file bytes
stream directly over authenticated Unix HTTP from registered store outputs. The
controller verifies size/hash, syncs files and commits indices before acknowledging
the complete manifest digest. Handoff releases worker logs/copies and GC roots;
interrupted acknowledgements resume physical and index cleanup. The executor
assigns a session-owned build directory and enables `keep-failed`. After resource
release it exposes sealed driver evidence through opaque references. Acknowledged
handoff releases that directory as well as worker copies and GC roots. Pending
executor directories remain accounted and protected. Host Nix-store GC is independent.

TTL collection physically deletes eligible files and rows in bounded batches,
including events and receipt payload references, with WAL checkpoints and incremental
vacuum. Unreferenced bodies and publication remnants have restart/sweep paths.
Independent pins and unexpired receipts remain readable after `execution_delete`.
Pinning never extends VM or execution-slot ownership.
