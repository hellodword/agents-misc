# Codex Delegation Prompting and Result Handling

Give each independent job a coherent outcome. When jobs run concurrently, assign ownership of shared files and tell each worker which evidence others will provide.

## Prompt composition

Use only the blocks that help with the task. Include concrete consumer behavior, symptoms, or relevant locations. Distinguish required checks from suggestions.

```xml
<task>
Deliver <outcome> for <consumer>. Relevant context and entrypoints are <context>.
</task>

<action_safety>
Work within <authorized scope>. Preserve <protected behavior or data>.
</action_safety>

<verification>
The user or project requires <specific gate>. Existing evidence covers <scope>.
Choose sufficient evidence for remaining risks. Explain any unverified boundary.
</verification>

<review_focus>
Identify a concrete failure, how to trigger it, and who is affected.
Cite supporting locations and distinguish evidence from inference.
</review_focus>
```

For authorized implementation, let the worker resolve routine issues and continue independent work when one part is blocked. Share results across jobs with the inputs they cover. After a change, repeat the checks affected by it.

## Follow-up

- Give a fresh thread enough context to act independently, especially after external changes or a transition to write access. For a known same-mode continuation, send the new information or use empty stdin for recovery.
- Preserve review severity, evidence, and uncertainty. Evaluate findings against actual consumers before acting within the parent authorization.
- Report the behavior delivered, relevant files, evidence and remaining risks. Include useful command results where available. If execution fails, relay the actual diagnostic and available identifiers.
