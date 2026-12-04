---
name: codex-delegate
description: Delegate implementation subtasks, root-cause investigations, diff reviews, or adversarial critiques to the stateful OpenAI Codex app-server runtime. Use when the user asks to consult or delegate work to Codex, run an adversarial or second-opinion review, or parallelize tasks across Codex and Antigravity subscriptions; do not trigger inside Codex itself.
---

# Codex Delegation

Invoke `node "<skill-dir>/scripts/delegate.mjs" <subcommand> [flags]` to drive the workspace-scoped `codex app-server` broker with container-native full access (`danger-full-access`, `approvalPolicy = "never"`). Never invoke interactive `codex` or stateless `codex exec` directly for delegation.

## Core Rules

1. **Feed all prompts and focus text via single-quoted Heredoc (`<<'EOF'`) on `stdin`:** Never inline multi-line instructions, file paths with special characters, or code snippets in shell arguments. `review` accepts no `stdin` text; use `adversarial-review` when custom focus is needed.
2. **State explicit task contracts:** Specify target files, constraints, what done looks like, and exact verification commands. For complex implementation, diagnosis, or adversarial review prompts, read [references/prompting.md](references/prompting.md).
3. **Default to fresh threads; pass `--resume-thread <thread-id>` only for same-mode continuation:**
   - Start a new thread (omit `--resume-thread`) for every new subtask, cross-module task, parallel job, review, and **whenever transitioning from read-only investigation (`task`) to implementation (`task --write`)** — synthesize confirmed `file:line` findings into a clean, self-contained `task --write` prompt.
   - Pass `--resume-thread <thread-id>` (preserving the original read-only or `--write` mode) only for: (a) **interruption/quota recovery** after Codex quota resets or transient errors clear (pipe empty `stdin` `</dev/null` to continue automatically, or send brief context), (b) **immediate write fix-up** for a minor edge case right after `task --write` before external edits occur, or (c) **immediate read-only follow-up** on a detail from a just-completed diagnostic run.
4. **Preserve review and failure boundaries:** After `review` or `adversarial-review`, present Codex's findings ordered by severity with exact `file:line` citations and wait for user direction before applying fixes unless explicitly pre-authorized. If `delegate.mjs` fails, report actionable `stderr` (and any emitted `Codex thread ID`) directly rather than fabricating a substitute Codex response.
5. **Target sibling repositories cleanly:** Pass `--cwd /workspaces/<repo>` when delegating work in an `--add-dir` peer repository so the broker and thread state bind to that Git root.

## Commands

Resolve `<DELEGATE>` to `<skill-dir>/scripts/delegate.mjs`. Leave `--model` and `--effort` (`none|minimal|low|medium|high|xhigh`) unset unless requested or warranted (`--model spark` maps to `gpt-5.3-codex-spark`). Every `task` output ends with `Codex thread ID: <thread-id>`.

### 1. Read-Only Investigation & Root-Cause Analysis (`task` without `--write`)

Automatically injects a non-mutation contract while preserving full container tool and network access for diagnostics:

```bash
node "<DELEGATE>" task <<'EOF'
<task>
Trace <symptom> across <files/modules>, verify root cause with non-mutating commands, and report exact file:line evidence without modifying files.
</task>
EOF
```

### 2. Write-Capable Implementation & Verification (`task --write`)

```bash
node "<DELEGATE>" task --write <<'EOF'
<task>
Implement <change> in <files>. Follow AGENTS.md conventions and run `<verification-command>` until passing.
</task>
<compact_output_contract>
List modified files, behavior changes, and exact verification command outcomes.
</compact_output_contract>
EOF
```

- **Resume a specific thread in the same read/write mode (quota recovery or immediate follow-up):**
  ```bash
  # Resume an interrupted write thread from where it stopped
  node "<DELEGATE>" task --write --resume-thread <thread-id> </dev/null

  # Immediate same-mode follow-up with delta instructions
  node "<DELEGATE>" task --write --resume-thread <thread-id> <<'EOF'
  Also handle the empty-slice case in <file> and re-run `<verification-command>`.
  EOF
  ```

### 3. Diff Review & Adversarial Critique

```bash
# Built-in Codex reviewer (no stdin text; scope: auto | working-tree | branch)
node "<DELEGATE>" review --scope auto
node "<DELEGATE>" review --base main --scope branch

# Structured ship/no-ship adversarial critique with custom focus on stdin
node "<DELEGATE>" adversarial-review --scope auto <<'EOF'
Focus on trust boundaries, concurrency/race hazards, state recovery, and contract regressions.
EOF
```

### 4. Asynchronous Parallel Jobs & Runtime Check

Append `--background` to `task`, `review`, or `adversarial-review` when dispatching independent concurrent jobs, then manage with explicit `<job-id>`:

```bash
node "<DELEGATE>" status --all
node "<DELEGATE>" status <job-id> --wait
node "<DELEGATE>" result <job-id>
node "<DELEGATE>" cancel <job-id>
node "<DELEGATE>" setup
```
