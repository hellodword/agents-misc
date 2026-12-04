# Codex Delegation Prompting & Result Handling

Prompt Codex like an operator: keep prompts compact, block-structured with XML tags, and explicit about completion and verification criteria. Prefer tighter contracts over inflating `--effort`.

## Reusable XML Prompt Blocks

Combine only the blocks relevant to the delegated task:

```xml
<task>
Concrete objective, target files/modules, repository constraints, and observed symptoms or reproduction commands.
</task>

<action_safety>
Keep edits scoped strictly to the named boundary. Preserve unrelated working-tree changes, existing public contracts, and AGENTS.md rules.
</action_safety>

<default_follow_through_policy>
Default to the most reasonable low-risk interpretation and keep going without asking routine questions. Stop only when missing context affects correctness, safety, or irreversible state.
</default_follow_through_policy>

<completeness_contract>
Resolve the delegated task end-to-end before stopping, including necessary edge-case handling and local verification.
</completeness_contract>

<verification_loop>
Run `<focused-check>` after editing, fix any failures introduced by the change, then run `<broader-gate>` and report exact exit codes and key output.
</verification_loop>

<grounding_rules>
Anchor every claim to observed code, command output, or test evidence with `file:line` citations. Separate confirmed facts from hypotheses.
</grounding_rules>

<compact_output_contract>
Return: (1) Summary, (2) Touched files or cited locations, (3) Verification commands & outcomes, (4) Residual risks or open questions.
</compact_output_contract>
```

## Task Composition Guidelines

1. **One cohesive unit per invocation:** Split independent subsystems into separate `task --background` runs rather than bundling unrelated objectives into one prompt.
2. **Fresh self-contained threads vs. `--resume-thread <thread-id>`:**
   - Default to a fresh thread with a self-contained prompt carrying exact `file:line` context (including when moving from a read-only investigation to `task --write` implementation, or after external edits changed the working tree).
   - When continuing an existing thread in the same read/write mode via `--resume-thread <thread-id>`, send only the incremental constraint/correction (or empty `stdin` `</dev/null` when recovering from a quota/transient interruption).
3. **Review vs. Adversarial Review:**
   - Use `review --scope <auto|working-tree|branch> [--base <ref>]` for general diff inspection without custom prompt text.
   - Use `adversarial-review --scope <auto|working-tree|branch> [--base <ref>]` with `stdin` focus text when stress-testing failure modes, race conditions, security boundaries, or migration safety.

## Result Handling Rules

1. **Preserve structure and evidence:** Keep Codex's verdict, severity ordering, `file:line` citations, and explicit separation between confirmed defects and inferences intact.
2. **Stop after review output:** Never auto-apply code edits from `review` or `adversarial-review` unless the user explicitly authorized immediate remediation in advance; present the prioritized findings and ask which items to fix.
3. **Report touched files:** After `task --write`, explicitly list every file Codex modified alongside its verification command results.
