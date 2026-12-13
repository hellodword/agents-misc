import { fileURLToPath } from "node:url";
import { CodexAppServerClient } from "../vendor/codex-companion/scripts/lib/app-server.mjs";
import {
  DEFAULT_CONTINUE_PROMPT,
  getCodexAvailability,
  readOutputSchema,
} from "../vendor/codex-companion/scripts/lib/codex.mjs";
import { collectReviewContext } from "../vendor/codex-companion/scripts/lib/git.mjs";
import {
  interpolateTemplate,
  loadPromptTemplate,
} from "../vendor/codex-companion/scripts/lib/prompts.mjs";

const companion = fileURLToPath(
  new URL("../vendor/codex-companion/", import.meta.url),
);

export function connect(cwd) {
  return CodexAppServerClient.connect(cwd, {
    disableBroker: true,
    capabilities: {
      experimentalApi: true,
      requestAttestation: false,
      optOutNotificationMethods: [
        "item/agentMessage/delta",
        "item/reasoning/summaryTextDelta",
        "item/reasoning/summaryPartAdded",
        "item/reasoning/textDelta",
      ],
    },
  });
}

export async function setup(cwd) {
  const cli = getCodexAvailability(cwd);
  if (!cli.available) throw new Error(cli.detail);
  const client = await connect(cwd);
  try {
    const { account, requiresOpenaiAuth } = await client.request(
      "account/read",
      { refreshToken: false },
    );
    const auth =
      account?.type ??
      (requiresOpenaiAuth === false
        ? "OpenAI login not required by this provider"
        : "login required");
    return {
      cli: cli.detail,
      auth,
      ready: Boolean(account) || requiresOpenaiAuth === false,
    };
  } finally {
    await client.close();
  }
}

export async function* pages(client, method, params) {
  const seen = new Set();
  let cursor;
  do {
    const page = await client.request(method, { ...params, cursor });
    yield* page.data;
    cursor = page.nextCursor;
    if (cursor && seen.has(cursor))
      throw new Error(`Repeated pagination cursor for ${method}.`);
    seen.add(cursor);
  } while (cursor);
}

async function checkEffort(
  client,
  { modelProvider, model, diagnostics },
  effort,
) {
  const description = `${modelProvider}/${model}`;
  let supported;
  try {
    for await (const entry of pages(client, "model/list", {
      modelProvider,
      includeHidden: true,
    })) {
      if (entry.model === model || entry.id === model) {
        supported = entry.supportedReasoningEfforts?.map(
          (item) => item.reasoningEffort,
        );
        break;
      }
    }
  } catch (error) {
    diagnostics.push(
      `Model catalog unavailable (${error.message}). Deferring --effort to Codex.`,
    );
    return;
  }
  if (!supported?.length) {
    diagnostics.push(
      `No advertised reasoning efforts for ${description}. Deferring --effort to Codex.`,
    );
  } else if (!supported.includes(effort)) {
    throw new Error(
      `Unsupported --effort "${effort}" for ${description}. Supported values: ${supported.join(", ")}.`,
    );
  }
}

export async function startThread(client, request, job, onThread) {
  const { cwd, kind, model, resumeThreadId, effort } = request;
  const options = {
    cwd,
    model,
    approvalPolicy: "never",
    sandbox: process.env.CODEX_DELEGATE_SANDBOX?.trim() || "danger-full-access",
  };
  const response = resumeThreadId
    ? await client.request("thread/resume", {
        ...options,
        threadId: resumeThreadId,
      })
    : await client.request("thread/start", {
        ...options,
        ephemeral: kind !== "task",
        ...(kind === "review" && model
          ? { config: { review_model: model } }
          : {}),
      });
  const { thread } = response;
  if (!thread?.id || (resumeThreadId && resumeThreadId !== thread.id))
    throw new Error("Codex returned an unexpected thread identity.");
  if (
    resumeThreadId &&
    (thread.status?.type === "active" ||
      thread.turns?.some((turn) => turn.status === "inProgress"))
  ) {
    throw new Error(`Codex reports active work on thread ${thread.id}.`);
  }
  job.model = response.model;
  job.modelProvider = response.modelProvider;
  onThread(thread.id);
  if (effort) await checkEffort(client, job, effort);
}

const readOnly = [
  "<read_only_contract>",
  "Inspect code and run non-mutating diagnostic or verification commands only.",
  "Do not create, edit, stage, commit, or delete any repository files.",
  "</read_only_contract>",
].join("\n");

export function turnRequest(
  { cwd, kind, prompt, target, write, effort, serviceTier },
  threadId,
) {
  if (kind === "review") {
    return [
      "review/start",
      {
        threadId,
        delivery: "inline",
        target:
          target.mode === "working-tree"
            ? { type: "uncommittedChanges" }
            : { type: "baseBranch", branch: target.baseRef },
      },
    ];
  }
  let text = prompt || DEFAULT_CONTINUE_PROMPT;
  let outputSchema;
  if (kind === "adversarial-review") {
    const context = collectReviewContext(cwd, target);
    text = interpolateTemplate(
      loadPromptTemplate(companion, "adversarial-review"),
      {
        REVIEW_KIND: "Adversarial Review",
        TARGET_LABEL: target.label,
        USER_FOCUS: prompt || "No extra focus provided.",
        REVIEW_COLLECTION_GUIDANCE: context.collectionGuidance,
        REVIEW_INPUT: context.content,
      },
    );
    outputSchema = readOutputSchema(
      `${companion}schemas/review-output.schema.json`,
    );
  }
  if (kind !== "task" || !write) {
    text = `${readOnly}\n\n${text}`;
  }
  return [
    "turn/start",
    {
      threadId,
      input: [{ type: "text", text, text_elements: [] }],
      effort,
      serviceTierForTurn: serviceTier,
      outputSchema,
    },
  ];
}
