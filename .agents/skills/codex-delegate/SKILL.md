---
name: codex-delegate
description: Delegate implementation, investigation, diff review, or adversarial critique to Codex when the user explicitly requests it or wants parallel work across Codex and Antigravity subscriptions. Do not trigger inside Codex itself.
---

# Codex Delegation

Run `node "<skill-dir>/scripts/delegate.mjs" <command> [flags]`. The examples use `<DELEGATE>` for that script. Each job has its own worker and direct Codex app-server connection. The runtime has full container access with `approvalPolicy = "never"`. Read-only tasks rely on instructions. Delegate only within the user's authorization.

## Dispatch

- Pass `--cwd /workspaces/<repo>` for a sibling repository. Job records and thread ownership follow the Git root.
- Describe the desired outcome, relevant context, permissions, and any required checks. For complex tasks or reviews, read [prompting and result handling](references/prompting.md).
- Send prompts and focus text on stdin with a single-quoted heredoc. Use `--json` for structured output. Keep diagnostics on stderr available when reporting a failure.
- Leave model settings unset to inherit Codex configuration. All three job types accept `--model <id>`. Tasks also accept `--effort <level>` and `--service-tier <tier>`. Explicit effort is checked against the actual model's advertised capabilities. Missing capability data produces a warning and passes the choice to Codex. The service tier override applies to this turn.

## Tasks and threads

Start a fresh thread for independent work and when moving from investigation to implementation. Include the necessary findings in the new prompt.

```bash
node "<DELEGATE>" task <<'EOF'
Trace <symptom> from <entrypoint> to the affected consumer. Report the cause,
supporting observations, and what remains uncertain.
EOF

node "<DELEGATE>" task --write <<'EOF'
Implement <outcome> within <scope>. Preserve <required behavior>.
Use the project's existing checks where sufficient and report the evidence.
EOF
```

Use `--resume-thread` for a same-mode follow-up or recovery after interruption or quota exhaustion. Only known persistent tasks in this workspace with matching write permission and no concurrent owner can resume. If ownership or mode cannot be established, start a fresh task with the relevant context. A Codex thread can outlive the container's local delegate records.

```bash
node "<DELEGATE>" task --write --resume-thread <thread-id> </dev/null

node "<DELEGATE>" task --resume-thread <thread-id> <<'EOF'
Check how the same failure affects <other consumer>.
EOF
```

## Reviews

Use `review` for the native diff reviewer with no stdin text. Use `adversarial-review` to supply focus. Both support `--scope auto|working-tree|branch` and a branch base.

```bash
node "<DELEGATE>" review --scope auto
node "<DELEGATE>" review --scope branch --base main
node "<DELEGATE>" adversarial-review --scope auto <<'EOF'
Trace cancellation and resource ownership. Identify observable failures,
their triggers, affected consumers, and supporting locations.
EOF
```

Keep reviews read-only. Report findings in severity order with supporting locations. Apply confirmed fixes when the parent task already authorizes remediation. Otherwise present findings for the user's decision.

## Lifetime and control

Foreground jobs follow their initiator. Interrupting the launcher or losing its parent requests cancellation. Run foreground jobs from a waiting shell or tool. When the parent is already PID 0 or 1 at startup, the launcher cannot distinguish a direct invocation from an orphan and declines foreground work. Append `--background` to any job command to let its worker continue independently in the current environment. Use the returned job ID for control.

```bash
node "<DELEGATE>" setup
node "<DELEGATE>" status --all
node "<DELEGATE>" status <job-id> --wait
node "<DELEGATE>" result <job-id>
node "<DELEGATE>" cancel <job-id>
```

`status` lists active and unconfirmed jobs. Use `--all` to include finished jobs. Leaving a viewer or reaching the wait limit ends observation only. A JSON response with `waitTimedOut` can be observed again.

Cancellation targets the active turn and commands attributable to this job. Inspect `status`, `turnStatus`, and `cleanup.status` separately. A turn may finish naturally during cancellation. Check `workerError` for failures such as a missing history write. Preserve edits and report unconfirmed results, actionable diagnostics, and available job and thread IDs. Inspect the original job before starting overlapping work.

The worker uses `flock` from util-linux for thread ownership. Records live under `CODEX_DELEGATE_STATE_DIR` or the XDG state directory's `codex-delegate/`, grouped by workspace. Within one workspace, `history/` holds confirmed results and can be cleared independently. Keep `jobs/` for active or unconfirmed work and `threads/` for ownership and resume.
