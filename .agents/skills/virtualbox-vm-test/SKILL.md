---
name: virtualbox-vm-test
description: Run multi-node Windows/Linux labs, Docker Compose, network services and desktop tests through prepared VirtualBox HTTP MCP. Use independent baseline clones, supervised commands and retained evidence. Host and baseline provisioning are separate tasks.
---

# VirtualBox VM Tests

## Prepare one batch

Keep test scripts, assertions and synthetic fixtures in the tested project. Check `service_get`, `template_list` and active `lab_list` before acquiring the shared FIFO slot. See the [administrator guide](https://github.com/hellodword/agents-misc/blob/master/tools/vm-test-mcp/preparation.md) for missing host, router ISO or template prerequisites.

Stage immutable inputs with `upload_create(kind="file")`, then PUT the manifest to `/manifest` and bytes to `/blob` under the private capability URL. Call `lab_create` with named nodes, ready `upload_ids` and the batch deadline. Default to headless nodes with all media disabled. Enable GUI, audio, 3D or an allowed `nodes[].media.camera` only when needed. Guest S3/S4 sleep is unsupported. Hypervisor `pause` and `resume` are available through `node_control`.

Choose `egress` at creation. The default `host` follows host DNS and routing, including host-managed FakeIP. The router filters visible destinations and the host governs the restored target. Use `egress="host-real"` for applications requiring public IPs. This requires the host's real-address resolver on loopback port 5300 and filters resolved addresses. Use separate labs for distinct policies. Set `internet=false` for an offline start.

## Run and observe

Read `lab_inspect` for node IDs, deliver inputs with `guest_file_put` and probe actual guest PATH, Python imports, Docker and Compose capabilities. Install missing project dependencies inside disposable nodes.

For `lab_create`, `command_start` and `wait`, `wait_seconds` ranges from 0 to 600. Use 0 alongside independent work. A timeout, disconnect or MCP cancellation ends observation only. Reuse the same tool, `request_id` and business arguments to reconcile a mutation. Only `wait_seconds` may change. Set the client timeout to at least 660 seconds for full observation windows.

- `command_start` first reserves `operation.target_id`. While dispatch is `pending`, repeat the original request or pass `wait.continue` as `targets` to `wait`. An operation target observes dispatch only.
- After `succeeded`, use `operation.result.id` as `command_id`. Default `finite` waits for `complete` including exit, group cleanup and output retention. Explicit `service` and `interactive` wait for `started`. Probe application readiness separately.
- On `failed`, inspect the receipt error. On `uncertain`, reconcile `operation_get`, the reserved target, `command_list` and actual command state before redispatch. Use `command_cancel` for an explicit stop and confirm termination.

## Network, desktop and faults

Use LAN DNS `NAME.lab.test` (default subnet `10.77.0.0/24`) between guests, especially for source-IP assertions. `endpoint_open` publishes TCP/UDP to allowed host clients and can rewrite source addresses. `network_set(internet=false)` revokes public flows and upstream DNS while retaining LAN, DHCP, local DNS, published access and Guest Control. Resume with a new request ID and `internet=true`. Inspect `egress`, `internet` and `network.state` in `lab_inspect`. A `suspect` lease awaits confirmation. A `degraded` network closes relays and requires inspecting `execution_events` before `network_recover`.

CLI commands run without interactive login in `context="service"`. For Windows GUI controls, image matching, secure-desktop UAC or firewall prompts, read [automation.md](references/automation.md) and use the [runner](assets/desktop-example/run.py), [scenario](assets/desktop-example/scenario.py) and [environment preparation](scripts/prepare-environments.ps1). Manage resolution through `node_display` and `lab_gui_set`. After an uncertain `node_input`, inspect a fresh `node_screenshot` before further input. Judge success from application state.

Preserve running faults for bounded inspection. Correlate `node_get` health across VirtualBox, Guest Control and commands with `lab_diagnose`, timestamp-aligned `service_observe` metrics and short `node_exec` diagnostics using absolute executable paths.

## Finish and retain evidence

Collect files with `guest_file_get` and page through `evidence_list` until items are empty or the cursor stops advancing. Use `evidence_get` for a fresh URL and pin evidence needed beyond its normal lifetime. Submit the conclusion via `lab_finish` or abandon queued or preparing work via `lab_cancel`. Confirm `cleanup.state="complete"` and released or unallocated resources before the next batch. Track evidence separately. For manual intervention, inspect the recorded error and resolve its cause before `execution_recover(scope="resources"|"evidence")`. Report concrete blockers and continue independent work.

`upload_get.expires` covers URL access alone. Read `retention` for the reason, eligibility, current action and deletion impact. Use `upload_delete` for unbound uploads. Bound inputs follow the execution. Only when the whole execution can be discarded after cleanup and evidence handoff, use `execution_delete` to remove its summary, all bound inputs and unpinned details. Pins and unexpired receipts remain independent.
