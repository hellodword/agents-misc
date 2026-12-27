# VM Test MCP

One Go module, one public MCP service, with separate VirtualBox and Nix domains
for disposable Windows/Linux VirtualBox labs and strict NixOS sandbox
tests on physical-host KVM. A lab contains independent linked clones and a private
router. Labs and Nix jobs share one persistent FIFO scheduler; commands within a
lab run concurrently. HTTP disconnects do not cancel tasks.

The controller runs as the VirtualBox owner. The Nix worker runs as an
ordinary Nix client outside `trusted-users`, authenticating its controller's UID
on a Unix socket. Both processes may use the same account. A root executor
creates a private Nix daemon endpoint and delegated cgroup for each job, using
the existing host store. Administrator configuration, these processes, VirtualBox
isolation and the Nix sandbox form the trusted boundary. Requests, uploads
and test code are untrusted. Guest escapes through VirtualBox vulnerabilities
and host resource exhaustion are outside this security boundary. The executor
and its session descendants share one service cgroup's memory limits, CPU
weight and task ceiling.

## Build and prepare

```sh
nix build .#vm-test-mcp --out-link result-vm-test-mcp
nix build .#vm-test-submit
nix build .#vm-test-router
```

The service package is available through `result-vm-test-mcp`; the router ISO is
`result/vm-test-router.iso`. The component's `just build` and `just router` recipes
use these separate links. The Windows preparation executable is
`result-vm-test-mcp/share/vm-test-mcp/guest/vm-test-guest-windows-amd64.exe`.

To build both packages into one output directory, run from the repository root:

```sh
just --justfile tools/vm-test-mcp/justfile build-all
```

This builds `.#vm-test-all`, prints its Nix store output path and creates
`result-vm-test-all`. The output combines both packages through symlinks: service
executables are under `bin/`, guest supervisors under `share/vm-test-mcp/guest/`,
and the router ISO is `vm-test-router.iso`. It also retains both packages' license
and source references. From `tools/vm-test-mcp`, the same command is `just build-all`.

These outputs target `x86_64-linux`. The service package includes the controller,
worker, root executor, container submission helper, Linux/Windows amd64 guest supervisors and
native VirtualBox API helper, and the xorriso seed-ISO builder. The router output is a
diskless NixOS Live ISO, built with ordinary files without mounts or KVM. It reads
squashfs on demand, uses tmpfs for writable state, and targets **1 vCPU / 256 MiB**.
The router uses the firmware framebuffer without native GPU modesetting. Its
primary serial console retains kernel, initrd and service output for diagnostics;
the framebuffer remains available for screenshots.

Follow [administrator preparation](preparation.md). All three services read the same
[annotated YAML](config.example.yaml) outside the Nix store. There is no config-file
permission requirement. Explicit sudo startup authorizes the current build and
the shared file's `executor` policy, which stays fixed for that process lifetime.
Top-level `state_dir` owns the role directories
`controller/` and `nix-worker/`. The controller and worker run as the same ordinary
account, with separate private directories, locks and databases. The worker socket
is `<state_dir>/nix-worker/worker.sock`. The root executor stores its state at
`/var/lib/vm-test-nix-executor` and listens at
`/run/vm-test-nix-executor/control.sock`; these paths are fixed.
Local `config.yaml` is Git-ignored. Optional backend blocks are commented
out until their administrator-owned inputs are ready. Configuring `virtualbox.router.iso`
enables VirtualBox even before templates are registered; `nix.enabled: true`
enables the Nix backend. `lab_create(nodes=[])`
starts just the router for boot and dynamic policy checks. Templates reference powered-off
snapshots directly; the service never modifies a source VM or creates a preparation
cache.

## Start and use

From the repository root, use separate host terminals. Build as the ordinary
account; the executor recipe explicitly uses sudo for its transient service:

```sh
just --justfile tools/vm-test-mcp/justfile serve       # Host: controller account.
just --justfile tools/vm-test-mcp/justfile nix-executor # Host: sudo, delegated transient service.
just --justfile tools/vm-test-mcp/justfile nix-worker   # Host: ordinary Nix worker account.
```

These development recipes build the package as needed, remain in the foreground
and read `tools/vm-test-mcp/config.yaml`. For production, bind the service to a
root-owned configuration such as `--config /etc/vm-test-mcp/config.yaml`.
Set `nix.enabled: true`, fill in the shared ordinary account's UID for
`nix.controller_uid` and `executor.worker_uid`, and set `executor.executable`.
The recipe passes its absolute path to the transient service. The administrator
trusts this configuration when invoking sudo; edits take effect after restart.
It requires systemd 254+, cgroup v2 and delegated cgroup support. Its recipe uses
`systemd-run --service-type=exec --pty --wait --collect`, `Delegate=yes`,
`DelegateSubgroup=supervisor`, `KillMode=mixed`, `TimeoutStopSec=6min`, `Restart=no`
and `UMask=0077`. `just nix-executor` sets `MemoryHigh=60%`, `MemoryMax=75%`,
`CPUWeight=40` and `TasksMax=16384` on the transient service.
No permanent unit is installed. `--collect` removes transient
unit metadata; executor records remain in its private state directory. Ctrl+C
runs bounded session shutdown; abnormal MainPID exit lets systemd terminate the
service's remaining processes. Restart reconciles the durable session receipts.
From `tools/vm-test-mcp`, use `just serve`, `just nix-executor`, `just nix-worker`
and `just nixos-test`.

Each new executor session requires at least **40 GiB free** on each filesystem
hosting `/var/lib/vm-test-nix-executor` and `/nix/store`. Insufficient space or a
failed check returns `storage_pressure` before the executor records a session.
Existing sessions and evidence cleanup remain available. This admission floor
is independent of the controller's evidence budget.

For an installed package, the equivalent service commands are:

```sh
vm-test-nix-worker --config /etc/vm-test/config.yaml
vm-test-mcp --config /etc/vm-test/config.yaml
```

Start each process as its configured account. When Nix is configured, worker availability is also needed for evidence accounting.
An offline worker pauses new labs/jobs/uploads and queued starts; existing
execution, controls, diagnosis and cleanup remain usable. For `gui: true`, start the controller
in the VM owner's graphical session. Headless is the node default. Executables
accept `--help`; startup errors exit 1, usage errors exit 2, success exits 0.
Diagnostics go to stderr. Streamable HTTP is at `/mcp`, authenticated with
`Authorization: Bearer TOKEN`, with optional exact Host/Origin allowlists (empty or omitted allows any). All token
holders share authority over all tasks.

Configure your Streamable HTTP MCP client against `/mcp` (`Authorization: Bearer <token>`)
with a single-call tool timeout of at least 660 seconds (covering the default
600-second observation window), or pass a smaller `wait_seconds` (`0..600`) per call.
`InitializeResult.instructions` advertises core queue, `(tool, request_id)` idempotency
(which excludes `wait_seconds`), `execution_id`, `wait_seconds`, and completion conventions
automatically. SSE carries structured results and 15-second transport heartbeats.
Disconnects, timeout and MCP cancellation end observation; explicit business
cancellation ends execution. Initial deployment starts from empty controller, worker
and executor state directories.

1. Prepare scripts and dependencies locally. Allocate file inputs with `upload_create`,
   PUT their immutable manifests and bytes, and wait for automatic `ready` state.
   Call `service_get` for protocol capabilities, backend status and effective limits,
   `template_list` for template pages, and `lab_list` for compact active/queued summaries.
2. Call `lab_create` with a fresh `request_id` (scoped per tool), a fixed list of named nodes (setting `media.camera` to an allowed camera alias when needed), optional ready `upload_ids`, and optional `wait_seconds` (`0..600`, default `600`; `0` enqueues and returns `continue` immediately).
   Select a deadline for one continuous test batch. Reusing a template creates
   independent clones with separate UUIDs, MACs and disks.
3. Creation waits for readiness and returns `{operation, wait}`. If the 600-second
   window expires, call `wait` with its `continue` targets. Read `lab_inspect` for
   node IDs. Identical business inputs reuse the receipt.
4. Use `command_start` with guest argv. The operation reserves `target_id` before
   dispatch. If `pending`, repeat the same request with the same `request_id`
   and adjust only `wait_seconds`, or pass `wait.continue` as `targets` to `wait`.
   After `succeeded`, use `operation.result.id` as `command_id` for `command_get`,
   `command_read` and numbered `command_input` packets. For `uncertain`, reconcile
   the receipt, reserved target and actual command state before any new dispatch.
   The default `finite` mode waits for exit, process-group cleanup and output
   retention. Explicit `service` or `interactive` mode waits for start. Probe
   application readiness separately. Unexpected exits outside `expected_exit_codes`
   (default `[0]`) schedule diagnostics for the affected node.
5. Deliver ready inputs through `guest_file_put`; reuse them across nodes in the
   same lab. Read fresh capabilities with `upload_get`. Collect files or guest tar
   archives with `guest_file_get`, and retrieve evidence through `evidence_get`.
6. Submit `passed`, `failed` or `inconclusive` and a summary through `lab_finish`.
   Confirm `cleanup.state: complete` before the next executor batch. Report an
   administrator blocker with its concrete resource cause and continue independent
   local work. Pin evidence needed beyond the retention period. Abandon queued
   or preparing tasks with `lab_cancel`. Later batches use a new execution identity. Extend only for
   concrete continued work using `lab_extend(seconds=…, reason=…)`.

The [API contract](contract.md) describes parameters, errors and transfer routes.
The distributed [VirtualBox workflow](../../.agents/skills/virtualbox-vm-test/SKILL.md)
and [NixOS workflow](../../.agents/skills/nixos-vm-test/SKILL.md) describe execution.

`upload_get.expires` describes only the access URL. `upload_get` and `upload_list`
report the owning `execution_id`, bytes and `retention` with the reason, eligibility
time when known, and cleanup options. Use `upload_delete` for an unbound upload.
`lab_finish` records the conclusion, collects evidence and releases lab resources.
After resource release and evidence handoff, `execution_delete` removes the
execution summary, all bound inputs and unpinned details together. Use it only
when the entire execution can be removed. Pins and live receipts remain independent.
For an ended Nix job with released resources and blocked evidence, deletion
also discards the worker and executor copies. Use `execution_recover` instead
if those files are needed.

Defaults allow one idle hour for unbound uploads, one day after successful
execution for details and bound lab inputs, seven days for other outcomes, and
30 days for summaries and receipts. Pins persist until released. Pressure can
reclaim eligible details earlier. See `service_get.limits` for configured values.
The evidence budget defaults to 40 GiB with reclamation to 32 GiB, and input
staging to 16 GiB with 8 GiB per upload. Protected data can pause admissions
while cleanup remains available.
VirtualBox guest S3 sleep/S4 hibernation are unsupported; hypervisor pause/resume
remains supported.

## Networks and evidence

Each lab has its own Internal Network, DHCP reservations and `NAME.lab.test` DNS.
The router applies reservations and protection before clients boot, so a slow
peer does not consume another guest's DHCP retry window. `planned_ipv4` is a
reservation; guest interface/address observations and application connectivity
assertions establish the actual network boundary separately.
LAN defaults to `10.77.0.0/24`; callers can select an RFC1918 subnet and disable DHCP.
Guest Control remains usable independently of networking. Docker/Compose run
inside Linux nodes, with their privileges scoped to that guest.

Lab initialization prepares the router and network first, then test nodes in
request order. `virtualbox.startup_parallelism` defaults to 1 (range 1..64) and
covers cloning through guest readiness. Waiting nodes acquire no resources and
start their individual timeout only when dispatched. The lab's execution deadline
includes this waiting time. Explicit runtime power operations use caller-selected
concurrency.

Choose the lab's fixed `egress` at creation. Both modes use the host's network
and routing policy. The router filters directly visible host addresses, internal
networks, administrator-protected CIDRs and other non-public destinations.

- `host` (default) forwards DNS through VirtualBox NAT DNS to the host resolver.
  It permits managed TCP/UDP to FakeIP addresses in `198.18.0.0/15` after host
  and administrator protections. The host resolves the final destination and
  applies its own access rules. On workstations with a local proxy, the active
  host egress stack can route some domains directly through split DNS or
  FakeIP rules. The router only sees the FakeIP.
- `host-real` uses the host's real-address DNS listener on `127.0.0.1:5300`.
  Choose this for browsers or clients that require public destination addresses.
  The router filters the resolved IPv4 address. Multiple domains sharing an IP
  can limit domain recognition when the host routes a connection.

For strict offline containment, use `internet=false` without published endpoints
or isolate the lab network.

For example, create a lab for a restricted browser using a configured template.

```json
{
  "request_id": "restricted-browser",
  "egress": "host-real",
  "nodes": [{ "name": "producer", "template": "linux" }]
}
```

The router sends public TCP/UDP port 53 queries through the selected DNS path,
keeps local registrations and leaves LAN DNS services available. It uses one
upstream with no fallback or public cache. IPv6 stays within the LAN.
`endpoint_open` publishes TCP/UDP through a source-filtered host relay and
loopback-only VirtualBox NAT forwarding. Source rewriting is allowed.

Public IPv4 TCP/UDP and upstream DNS default on. Pass `internet: false` to
`lab_create` for an offline start. To disconnect after initialization, use
`network_set` with the lab ID.

```json
{
  "request_id": "offline-test",
  "lab_id": "<lab-id>",
  "internet": false
}
```

This revokes ordinary outbound connections and retains LAN, DHCP, local DNS,
Guest Control and published access. To restore the original DNS path, call
`network_set` with a fresh request ID and `internet: true`. `lab_inspect`
reports the declared `egress` and `internet`. During a change, `network.state`
is `pending` until the router confirms the policy as `ready`. If application
fails, the declaration remains available for recovery in `degraded`.
Create a new lab for a different resolver policy.

Policy updates are nftables transactions. Expiring leases require control
heartbeats. A late heartbeat marks policy observation `suspect` while the last
confirmed, unchanged lease remains valid. Router identity failures, unsuccessful
policy or host-protection updates and lease expiry degrade networking and
close host relays.
`lab_inspect.network` retains stage, cause, budget, lock/execution time, lease deadline
and router identity. `network_recover` validates and restores declared egress/entries.
`service_observe` exposes a bounded recent window of host pressure, controller
quota/throttling and call wait/execution times. Faults retain a before/after window
as an artifact without extending VM occupancy. Missing and unsupported metrics
remain explicit; use concurrent evidence before attributing a fault to CPU load.
`network_set` also has independent DHCP and node registration options. Adjust
guest addresses, routes and firewalls through commands and renew leases as needed. A lab's LAN subnet stays fixed. `node_network_link` controls its
first NIC's cable. Media omitted from node requests is disabled.

Clones default to `GUI/AutoresizeGuest=false`; `node_display(auto_resize=…)` changes
it. `lab_gui_set(max_guest_resolution="any"|"auto")` manages the global resolution
limit (default `any`), journals its previous value and restores it during cleanup.
An external edit causes a cleanup conflict instead of being overwritten.

Automatic login is optional. Native input/screenshots work before login; CLI
commands use the prepared guest privilege boundary. Python and Docker/Compose are
optional tools discovered in guest PATH, with installation handled by test workflows.
Windows readiness waits for OOBE completion, so commands cannot start on its
temporary setup desktop. It does not require a logged-in user.

Native input is serialized per node. An `uncertain` receipt means delivery could
not be confirmed; inspect a screenshot before choosing another action. Delivery
is separate from application assertions. Video, NIC and metrics captures produce
artifacts. Automatic evidence bundles include available VM logs, screenshots, initialization and system-service observations. Logs use byte offsets and base64 payloads, including for UTF-8 text.

## Faults, diagnostics and cleanup

`lab_get` separates `phase` (`queued`, `preparing`, `running`, `ended`), `result`
and `cleanup`. Queue views expose position and blocking task; resource states
distinguish `unallocated` from `released`. `lab_list` defaults to active work,
including blocked cleanup; request `phase=ended` or `all` for compact history.
Task status omits histories and command payloads. `command_get` reads status and
stdin progress; `command_details` reads argv/cwd/environment. `command_input_read`
reads retained stdin by sequence and byte window. Command, endpoint, capture and
upload lists have separate pagination. Stdin acceptance, durable guest delivery
and OS pipe writes are distinct; application consumption needs its own assertion.
Use `node_get` for preparation progress, expected power state,
capabilities and the last observation of VirtualBox, Guest Control and command
service health. Each observation records its time, last success and bounded error.
Task status also exposes router preparation. Each preparation record has its own
start, stage start and deadline; peer cancellation retains the initiating cause.

A preparation failure ends the lab after collecting evidence within a shared
30-second budget. Running faults retain the lab and healthy nodes until the caller
finishes/cancels or the task deadline expires. A node's unavailable capability
recovers after two successful observations. Power actions record their expected
transition, so an intentional pause or shutdown does not become a lost-node alarm.

Use `lab_diagnose(lab_id, node_ids?)` during preparation or execution. Omitting
node IDs collects the whole lab, including its router. Available evidence is kept
even if other collectors time out. `node_exec` executes a short absolute guest
argv directly through Guest Control, independently of command-service readiness;
its default budget is 10 seconds and maximum is 30 seconds. The receipt reports
the expected-exit judgment, observed exit code or range, termination and evidence
ID. The artifact retains bounded stdout/stderr. Unconfirmed termination stays `uncertain`.
Use `command_start` for ordinary workloads and process-group supervision.

Cleanup closes published entries immediately, limits evidence collection and
records resource steps and retry counts. `execution_recover(execution_id=…, scope="resources")` retries remaining
resources of an ended task. A `blocked` cleanup keeps the FIFO occupied;
inspect its resource errors before a new retry. Nix jobs expose `result`,
`resources` and `evidence` independently. The executor seals the private endpoint,
interrupts its daemons, uses `cgroup.kill` after the 30-second grace period, and
confirms an empty group within a five-minute resource budget. The worker also
confirms client exit. Resource release frees the execution slot while evidence
indexing and verified handoff continue. `execution_recover(execution_id=…, scope="resources"|"evidence")`
resumes the original execution’s release or evidence handoff. Manual blockers return actionable
`attention` and leave automatic wait continuations.

The annotated config groups deadlines under `tasks`, backend/router/network policy
under `virtualbox`, worker settings under `nix`, privileged session policy under
`executor`, and retention/upload limits under
`storage`. Timeouts use units such as `30s`, `10m` and `1h`. `service_get` exposes the
effective probe, diagnosis and cleanup limits.

## NixOS submissions

`packages.x86_64-linux.vm-test-submit` is an independent client package with its
own source identity and checks. External flakes can select
`inputs.vm-tests.packages.x86_64-linux.vm-test-submit`, or invoke it directly:

```sh
nix run github:hellodword/agents-misc#vm-test-submit -- \
  --config /absolute/client.yaml --test '.#checks.x86_64-linux.integration'
```

The [client configuration](client.example.yaml) contains `endpoint` and `token`.
The tested project supplies its locked Nix environment. In this repository,
`just --justfile tools/vm-test-mcp/justfile nixos-test` uses
`tools/vm-test-mcp/client.yaml` and the bundled three-node KVM smoke module.
The smoke module starts three nodes with 2 vCPUs and 1024 MiB RAM each and checks
CPU counts and inter-node connectivity.

Automatic submission allocates an input, evaluates and retains the test derivation,
exports its closure, uploads missing objects, submits the job and observes its
result. Progress summaries go to stderr (and Nix preparation failures include the
path and trailing lines of `inputs/prepare.log`); full preparation and task logs are files.
Stdout contains one final JSON result. The local workspace defaults to
`tmp/agent/vm-test-runs/ID` and retains `run.json`, `inputs/submission.json`,
`inputs/prepare.log`, `task.log`, `result.json` and `evidence.json`.

Registered evidence downloads by default, with size/SHA-256 verification and
resumption of partial downloads. `--evidence manifest` retains the inventory for
later retrieval. `result.json` separates the remote result from local `downloads`.
A passed test with released resources, complete handoff and the requested local
evidence mode exits 0. Execution, transport or evidence failures exit 1; invalid
usage or client configuration exits 2.

```sh
nix run github:hellodword/agents-misc#vm-test-submit -- \
  --config /absolute/client.yaml --smoke-project /absolute/project-dir --work-dir /absolute/retained/workspace
nix run github:hellodword/agents-misc#vm-test-submit -- \
  --config /absolute/client.yaml --test '.#checks.x86_64-linux.integration' \
  --override-input core 'git+file:///workspaces/nixos-config?dir=infra' \
  --apply 't: t' --timeout-seconds 3600 --evidence manifest
```

The same workspace resumes its recorded request, project, optional `--override-input`
bindings, optional `--apply` expression, evaluated derivation and accepted job
even after checkout changes or an interrupted reply. Omit `--smoke-project` on
resume or supply the same absolute project path. Pre-created empty owner-matched `--work-dir` and `--cache-dir` directories (`0750`/`0755`/`0775`) are tightened automatically to `0700`. An expired unaccepted
upload gets a new reservation for that saved derivation. A fresh workspace and
request produce a fresh test run. `--timeout-seconds` applies in both call forms;
0 selects the server default. Ctrl-C stops local observation while the remote
task keeps its deadline. Explicit `nix_job_cancel(execution_id=…)` ends the remote job.

For submission through an MCP tool, allocate `upload_create(kind="cache")` and run:

```sh
nix run github:hellodword/agents-misc#vm-test-submit -- \
  --test '.#checks.x86_64-linux.integration' \
  --request-id integration-001 --upload-id UPLOAD_ID --upload-url UPLOAD_URL \
  --work-dir /absolute/ignored/task-workspace --timeout-seconds 3600
```

Stdout is the public argument object for `nix_job_create`: `request_id`, `upload_id`
and an explicitly supplied `timeout_seconds`. The manifest binds the derivation,
system and test run identity. Keep the workspace’s `derivation` GC-root link until
the accepted job ID is recorded, then remove that link. Automatic mode performs
this release after journaling acceptance. Keep metadata and useful logs for review.

The shared local export cache defaults to the user cache directory with a 16 GiB
retained budget; `--cache-dir` and `--cache-bytes` select its location and budget.
Unchanged object digests and dependency exports are reused. The client queries the
missing-object inventory and uploads at most four objects concurrently. Cache
reclamation preserves the current upload. The server shares immutable input
objects across uploads and backends and reserves physical bytes once per digest.

The driver adapter uses the consuming project’s locked framework, node definitions,
script checks and dependencies. Its fresh top-level derivation disables substitution.
The worker checks the full derivation graph for sandbox exceptions. Fixed-output
dependencies must exist in the session store or be available from trusted caches.
Ordinary dependencies can use the host's configured substituters during the build.
`driver-result.json` records initialization, script outcome and global timeout;
`driver-diagnostics.json`, original output, logs and available final screenshots
record collection quality. Diagnostics share 30 seconds across nodes before release.
Nix client exits remain process observations. `execution.test` supplies the driver
outcome. Failure before the build phase records `test_started: false`; an unavailable
driver receipt records `test_started: null` and an unconfirmed test outcome.

`adapter.nix` verifies `upgrade-result.json` before publishing the build output.
Strict upgrade checks require `warnings == []`. A `.upgrade` target can report
warnings declared by the test. Both require a valid version 1 report with
`required` set to `passed`. Ordinary tests can omit the file. A validation failure
appears in `driver-error.log` and changes a passed or unconfirmed driver receipt
to failed in the retained evidence.

The executor retains each job’s build directory with `keep-failed`, seals it after
its cgroup is empty, and exposes task-bound ordinary-file evidence. The worker
indexes successful outputs and retained failed evidence. Each handoff attempt has
a five-minute budget. Controller size/hash verification and durable publication
precede acknowledgement; acknowledgement releases temporary build directories,
worker copies and output GC roots. The host Nix store keeps its own GC policy.
`resources`, `collection`, `evidence` and local `downloads` are independent states.
Use `execution_recover` on the original execution for resource or handoff recovery.
See [recovery](preparation.md#recovery) for host ownership and recovery procedures.

## Development and verification

```sh
just --justfile tools/vm-test-mcp/justfile test
nix build --no-link .#checks.x86_64-linux.vm-test-native
nix build --no-link .#checks.x86_64-linux.vm-test-router
nix flake check --no-build --no-write-lock-file
```

The default tests inject synthetic virtualization adapters and use local HTTP/Unix
sockets. They run Go vet, the race detector and supervisor cross compilation.
SQLite extension loading is compiled out with `sqlite_omit_load_extension`.
The standalone client package evaluates its generated observer through Nix and
runs the locked NixOS driver through success, assertion failure, initialization
failure and global timeout. It also executes the adapter's generated build
commands for strict, `.upgrade` and ordinary targets.
SDK ABI tests load a synthetic C API library. Router builds inspect EFI boot content, squashfs, initialization units and bundled tools. These checks are implementation evidence;
complete [real-host acceptance](preparation.md#acceptance) after setup.

The official VirtualBox SDK 7.2.20 is fetched with its published checksum in a
separate derivation, without `pkgs.virtualbox`; the helper loads the administrator's
installed library. Keep its binary cache separate from VirtualBox product builds.
Packages carry component notices and SDK C source for rebuilding/relinking.
Build recipes do not publish or push artifacts.
