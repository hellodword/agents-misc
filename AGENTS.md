# Agent Rules

Priority ([license](.agents/LICENSE.agent-rules-kit)): system > user > safety > project > local > `.agents` > defaults. Narrower scope and authoritative configs win; make reversible choices.

## Targeted loading

Load context and [routes](.agents/rules/index.md) on demand. Verify facts in docs, run proportional checks, fix root causes, and write direct docs.

## Safety and authorization

Protect secrets and user data. Destructive ops, contract breaks, weaker auth, bad licenses, or deploys need approval. Never weaken tests, mutate host state, or edit lockfiles. Stage authorized commits via `git add --` (`-N` for flake files).

## Temporary workspace and retention

Use `$TMPDIR` or `tmp/agent/`, clean scratch, and report changes, checks, limits, and commits.
