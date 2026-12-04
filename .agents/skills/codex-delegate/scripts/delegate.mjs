#!/usr/bin/env node
import { spawn } from "node:child_process";
import { existsSync, mkdirSync } from "node:fs";
import { homedir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import {
  buildPersistentTaskThreadName,
  DEFAULT_CONTINUE_PROMPT,
  getCodexAvailability,
  runAppServerTurn,
} from "../vendor/codex-companion/scripts/lib/codex.mjs";
import {
  readStoredJob,
  sortJobsNewestFirst,
} from "../vendor/codex-companion/scripts/lib/job-control.mjs";
import { renderTaskResult } from "../vendor/codex-companion/scripts/lib/render.mjs";
import {
  generateJobId,
  listJobs,
  upsertJob,
  writeJobFile,
} from "../vendor/codex-companion/scripts/lib/state.mjs";
import {
  appendLogLine,
  createJobLogFile,
  createJobProgressUpdater,
  createJobRecord,
  createProgressReporter,
  runTrackedJob,
} from "../vendor/codex-companion/scripts/lib/tracked-jobs.mjs";
import { resolveWorkspaceRoot } from "../vendor/codex-companion/scripts/lib/workspace.mjs";

const SELF_PATH = fileURLToPath(import.meta.url);
const DEFAULT_COMPANION = fileURLToPath(
  new URL(
    "../vendor/codex-companion/scripts/codex-companion.mjs",
    import.meta.url,
  ),
);
const COMPANION = process.env.CODEX_COMPANION_PATH || DEFAULT_COMPANION;
const STATE_ROOT =
  process.env.CLAUDE_PLUGIN_DATA ||
  process.env.CODEX_DELEGATE_STATE_DIR ||
  join(
    process.env.XDG_STATE_HOME || join(homedir(), ".local", "state"),
    "codex-delegate",
  );

process.env.CLAUDE_PLUGIN_DATA = STATE_ROOT;
process.env.DO_NOT_TRACK = "1";

const PUBLIC_SUBCOMMANDS = new Set([
  "setup",
  "task",
  "review",
  "adversarial-review",
  "status",
  "result",
  "cancel",
]);

const VALID_EFFORTS = new Set([
  "none",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
]);
const MODEL_ALIASES = new Map([["spark", "gpt-5.3-codex-spark"]]);

const READ_ONLY_PREFIX = [
  "<read_only_contract>",
  "Inspect code and run non-mutating diagnostic or verification commands only.",
  "Do not create, edit, stage, commit, or delete any repository files.",
  "</read_only_contract>",
].join("\n");

function printUsage(stream = process.stdout) {
  stream.write(
    [
      "Usage:",
      "  node delegate.mjs setup [--cwd <dir>] [--json]",
      "  node delegate.mjs task [--cwd <dir>] [--write] [--resume-thread <thread-id>] [--background] [--model <id|spark>] [--effort <none|minimal|low|medium|high|xhigh>] [--json] [<<'EOF']",
      "  node delegate.mjs review [--cwd <dir>] [--scope <auto|working-tree|branch>] [--base <ref>] [--background|--wait] [--model <id>] [--json]",
      "  node delegate.mjs adversarial-review [--cwd <dir>] [--scope <auto|working-tree|branch>] [--base <ref>] [--background|--wait] [--model <id>] [--json] [<<'EOF']",
      "  node delegate.mjs status [job-id] [--cwd <dir>] [--all] [--wait] [--json]",
      "  node delegate.mjs result <job-id> [--cwd <dir>] [--json]",
      "  node delegate.mjs cancel <job-id> [--cwd <dir>] [--json]",
      "",
    ].join("\n"),
  );
}

function fail(message, code = 1) {
  process.stderr.write(`${message}\n`);
  process.exit(code);
}

async function readPipedStdin() {
  if (process.stdin.isTTY) {
    return "";
  }
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk)));
  }
  return Buffer.concat(chunks).toString("utf8").trim();
}

function normalizeModel(model) {
  if (model == null) return null;
  const trimmed = String(model).trim();
  if (!trimmed) return null;
  return MODEL_ALIASES.get(trimmed.toLowerCase()) ?? trimmed;
}

function normalizeEffort(effort) {
  if (effort == null) return null;
  const trimmed = String(effort).trim().toLowerCase();
  if (!trimmed) return null;
  if (!VALID_EFFORTS.has(trimmed)) {
    fail(
      `Unsupported --effort "${effort}". Expected one of: none, minimal, low, medium, high, xhigh.`,
    );
  }
  return trimmed;
}

function shorten(text, maxLength = 72) {
  const compact = String(text ?? "")
    .replace(/\s+/g, " ")
    .trim();
  if (compact.length <= maxLength) return compact;
  return `${compact.slice(0, maxLength - 1).trimEnd()}…`;
}

function firstMeaningfulLine(text, fallback = "") {
  const line = String(text ?? "")
    .split(/\r?\n/)
    .map((entry) => entry.trim())
    .find(Boolean);
  return line ? shorten(line, 96) : fallback;
}

function ensureCodexReady(cwd) {
  const availability = getCodexAvailability(cwd);
  if (!availability.available) {
    fail(availability.detail || "Codex CLI is not available in PATH.");
  }
}

function validateResumeThread(
  workspaceRoot,
  threadId,
  isWrite,
  excludeJobId = null,
) {
  const matching = sortJobsNewestFirst(listJobs(workspaceRoot)).filter(
    (job) =>
      job.jobClass === "task" &&
      job.threadId === threadId &&
      job.id !== excludeJobId,
  );
  const active = matching.find(
    (job) => job.status === "queued" || job.status === "running",
  );
  if (active) {
    fail(
      `Thread ${threadId} already has an active job (${active.id}). Check \`status ${active.id}\` first.`,
    );
  }
  const latest = matching[0];
  if (latest && Boolean(latest.write) !== isWrite) {
    const recordedMode = latest.write ? "write-enabled (--write)" : "read-only";
    const requestedMode = isWrite ? "write-enabled (--write)" : "read-only";
    fail(
      `Mode mismatch for thread ${threadId}: thread was created as ${recordedMode}, requested ${requestedMode}. Start a fresh task thread instead.`,
    );
  }
}

function formatTaskOutput(renderedBody, threadId) {
  const base = renderedBody.endsWith("\n") ? renderedBody : `${renderedBody}\n`;
  if (!threadId) return base;
  return `${base}\nCodex thread ID: ${threadId}\n`;
}

async function executeTaskRequest(request, onProgress) {
  const workspaceRoot = resolveWorkspaceRoot(request.cwd);
  ensureCodexReady(request.cwd);

  const resumeThreadId = request.resumeThreadId || null;
  if (resumeThreadId) {
    validateResumeThread(
      workspaceRoot,
      resumeThreadId,
      Boolean(request.write),
      request.jobId,
    );
  }

  const title = resumeThreadId ? "Codex Resume" : "Codex Task";
  const result = await runAppServerTurn(workspaceRoot, {
    resumeThreadId,
    prompt: request.prompt,
    defaultPrompt: resumeThreadId ? DEFAULT_CONTINUE_PROMPT : "",
    model: request.model,
    effort: request.effort,
    sandbox: "danger-full-access",
    onProgress,
    persistThread: true,
    threadName: resumeThreadId
      ? null
      : buildPersistentTaskThreadName(
          request.prompt || DEFAULT_CONTINUE_PROMPT,
        ),
  });

  const rawOutput =
    typeof result.finalMessage === "string" ? result.finalMessage : "";
  const failureMessage = result.error?.message ?? result.stderr ?? "";
  const rendered = renderTaskResult(
    {
      rawOutput,
      failureMessage,
      reasoningSummary: result.reasoningSummary,
    },
    {
      title,
      jobId: request.jobId ?? null,
      write: Boolean(request.write),
    },
  );
  const payload = {
    status: result.status,
    jobId: request.jobId ?? null,
    threadId: result.threadId,
    rawOutput,
    touchedFiles: result.touchedFiles,
    reasoningSummary: result.reasoningSummary,
    ...(failureMessage && result.status !== 0 ? { error: failureMessage } : {}),
  };

  return {
    exitStatus: result.status,
    threadId: result.threadId,
    turnId: result.turnId,
    payload,
    rendered,
    summary: firstMeaningfulLine(
      rawOutput,
      firstMeaningfulLine(failureMessage, `${title} finished.`),
    ),
    jobTitle: title,
    jobClass: "task",
    write: Boolean(request.write),
  };
}

async function handleTaskCommand(argv) {
  let parsed;
  try {
    parsed = parseArgs({
      args: argv,
      strict: true,
      allowPositionals: false,
      options: {
        cwd: { type: "string", short: "C" },
        write: { type: "boolean", default: false },
        "resume-thread": { type: "string" },
        background: { type: "boolean", default: false },
        model: { type: "string", short: "m" },
        effort: { type: "string" },
        json: { type: "boolean", default: false },
      },
    });
  } catch (err) {
    fail(
      `${err.message}\nFeed task prompts via stdin (<<'EOF') rather than positional arguments.`,
    );
  }

  const values = parsed.values;
  const targetCwd = values.cwd
    ? resolve(process.cwd(), values.cwd)
    : process.cwd();
  const workspaceRoot = resolveWorkspaceRoot(targetCwd);
  const isWrite = Boolean(values.write);
  const resumeThreadId =
    values["resume-thread"] !== undefined
      ? values["resume-thread"].trim()
      : null;
  if (values["resume-thread"] !== undefined && !resumeThreadId) {
    fail("--resume-thread requires a non-empty thread ID.");
  }

  const model = normalizeModel(values.model);
  const effort = normalizeEffort(values.effort);
  const stdinText = await readPipedStdin();

  if (!resumeThreadId && stdinText.length === 0) {
    fail("Task prompt is required on stdin (<<'EOF').");
  }

  if (resumeThreadId) {
    validateResumeThread(workspaceRoot, resumeThreadId, isWrite);
  }

  const effectivePrompt =
    stdinText.length > 0 &&
    !isWrite &&
    !stdinText.includes("<read_only_contract>")
      ? `${READ_ONLY_PREFIX}\n\n${stdinText}`
      : stdinText;

  const title = resumeThreadId ? "Codex Resume" : "Codex Task";
  const summarySource =
    stdinText || (resumeThreadId ? `Resume ${resumeThreadId}` : "Task");
  const job = createJobRecord({
    id: generateJobId("task"),
    kind: "task",
    kindLabel: "rescue",
    title,
    workspaceRoot,
    jobClass: "task",
    summary: shorten(summarySource),
    write: isWrite,
    ...(resumeThreadId ? { threadId: resumeThreadId } : {}),
  });

  const request = {
    cwd: targetCwd,
    model,
    effort,
    prompt: effectivePrompt,
    write: isWrite,
    resumeThreadId,
    jobId: job.id,
  };

  if (values.background) {
    ensureCodexReady(targetCwd);
    const logFile = createJobLogFile(workspaceRoot, job.id, job.title);
    appendLogLine(logFile, "Queued for background execution.");

    const worker = spawn(
      process.execPath,
      [SELF_PATH, "task-worker", "--cwd", targetCwd, "--job-id", job.id],
      {
        cwd: targetCwd,
        env: process.env,
        detached: true,
        stdio: "ignore",
      },
    );
    worker.unref();

    const queuedRecord = {
      ...job,
      status: "queued",
      phase: "queued",
      pid: worker.pid ?? null,
      logFile,
      request,
    };
    writeJobFile(workspaceRoot, job.id, queuedRecord);
    upsertJob(workspaceRoot, queuedRecord);

    const payload = {
      jobId: job.id,
      status: "queued",
      title: job.title,
      summary: job.summary,
      logFile,
    };
    if (values.json) {
      process.stdout.write(`${JSON.stringify(payload, null, 2)}\n`);
    } else {
      process.stdout.write(
        `${payload.title} started in the background as ${payload.jobId}. Check \`status ${payload.jobId}\` for progress.\n`,
      );
    }
    return;
  }

  const logFile = createJobLogFile(workspaceRoot, job.id, job.title);
  const progress = createProgressReporter({
    stderr: !values.json,
    logFile,
    onEvent: createJobProgressUpdater(workspaceRoot, job.id),
  });
  let execution;
  try {
    execution = await runTrackedJob(
      job,
      () => executeTaskRequest(request, progress),
      {
        logFile,
      },
    );
  } catch (err) {
    const stored = readStoredJob(workspaceRoot, job.id);
    const threadId = stored?.threadId ?? resumeThreadId ?? null;
    const message = err instanceof Error ? err.message : String(err);
    if (values.json) {
      process.stdout.write(
        `${JSON.stringify({ status: 1, jobId: job.id, threadId, error: message }, null, 2)}\n`,
      );
    } else {
      process.stderr.write(`${message}\n`);
      if (threadId) {
        process.stdout.write(`Codex thread ID: ${threadId}\n`);
      }
    }
    process.exitCode = 1;
    return;
  }

  if (values.json) {
    process.stdout.write(`${JSON.stringify(execution.payload, null, 2)}\n`);
  } else {
    process.stdout.write(
      formatTaskOutput(execution.rendered, execution.threadId),
    );
  }
  if (execution.exitStatus !== 0) {
    process.exitCode = execution.exitStatus;
  }
}

async function handleTaskWorkerCommand(argv) {
  const { values } = parseArgs({
    args: argv,
    strict: true,
    allowPositionals: false,
    options: {
      cwd: { type: "string", short: "C" },
      "job-id": { type: "string" },
    },
  });
  if (!values["job-id"]) {
    fail("Missing required --job-id for task-worker.");
  }
  const targetCwd = values.cwd
    ? resolve(process.cwd(), values.cwd)
    : process.cwd();
  const workspaceRoot = resolveWorkspaceRoot(targetCwd);
  const storedJob = readStoredJob(workspaceRoot, values["job-id"]);
  if (!storedJob || !storedJob.request) {
    fail(`Stored job ${values["job-id"]} is missing its request payload.`);
  }
  const logFile =
    storedJob.logFile ??
    createJobLogFile(workspaceRoot, storedJob.id, storedJob.title);
  const progress = createProgressReporter({
    stderr: false,
    logFile,
    onEvent: createJobProgressUpdater(workspaceRoot, storedJob.id),
  });
  await runTrackedJob(
    { ...storedJob, workspaceRoot, logFile },
    () => executeTaskRequest(storedJob.request, progress),
    { logFile },
  );
}

function requirePositionalJobId(subcmd, args) {
  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];
    if (arg === "--") {
      if (args[i + 1]) return;
      break;
    }
    if ((arg === "--cwd" || arg === "-C") && i + 1 < args.length) {
      i += 1;
      continue;
    }
    if (arg.startsWith("--cwd=")) {
      continue;
    }
    if (!arg.startsWith("-")) {
      return;
    }
  }
  fail(
    `\`${subcmd}\` requires an explicit <job-id>. Run \`status\` to list known jobs.`,
  );
}

const rawArgs = process.argv.slice(2);
if (rawArgs.length === 0 || rawArgs[0] === "-h" || rawArgs[0] === "--help") {
  printUsage(rawArgs.length === 0 ? process.stderr : process.stdout);
  process.exit(rawArgs.length === 0 ? 1 : 0);
}

if (!existsSync(COMPANION)) {
  fail(`Missing bundled codex-companion runtime at: ${COMPANION}`, 2);
}

mkdirSync(STATE_ROOT, { recursive: true, mode: 0o700 });

const subcmd = rawArgs[0];
const subArgs = rawArgs.slice(1);

if (subcmd === "task") {
  await handleTaskCommand(subArgs);
  process.exit(process.exitCode ?? 0);
}

if (subcmd === "task-worker") {
  await handleTaskWorkerCommand(subArgs);
  process.exit(process.exitCode ?? 0);
}

if (!PUBLIC_SUBCOMMANDS.has(subcmd)) {
  process.stderr.write(`Unknown subcommand "${subcmd}".\n`);
  printUsage(process.stderr);
  process.exit(1);
}

if (subcmd === "result" || subcmd === "cancel") {
  requirePositionalJobId(subcmd, subArgs);
}

let targetCwd = process.cwd();
const forwardFlags = [];

for (let i = 0; i < subArgs.length; i += 1) {
  const arg = subArgs[i];
  if (arg === "--") {
    forwardFlags.push(...subArgs.slice(i));
    break;
  }
  if ((arg === "--cwd" || arg === "-C") && i + 1 < subArgs.length) {
    targetCwd = resolve(targetCwd, subArgs[++i]);
    continue;
  }
  if (arg.startsWith("--cwd=")) {
    targetCwd = resolve(targetCwd, arg.slice("--cwd=".length));
    continue;
  }
  forwardFlags.push(arg);
}

const stdinText = await readPipedStdin();
if (subcmd === "review" && stdinText.length > 0) {
  fail(
    "`review` uses the built-in Codex diff reviewer and does not accept stdin focus text. Use `adversarial-review` when supplying custom focus instructions.",
  );
}

const finalArgs = [COMPANION, subcmd, "--cwd", targetCwd, ...forwardFlags];
if (subcmd === "adversarial-review" && stdinText.length > 0) {
  if (!forwardFlags.includes("--")) {
    finalArgs.push("--");
  }
  finalArgs.push(stdinText);
}

const child = spawn(process.execPath, finalArgs, {
  cwd: targetCwd,
  env: {
    ...process.env,
    CLAUDE_PLUGIN_DATA: STATE_ROOT,
    DO_NOT_TRACK: "1",
  },
  stdio: ["ignore", "pipe", "pipe"],
});

child.stdout.on("data", (chunk) => process.stdout.write(chunk));
child.stderr.on("data", (chunk) => process.stderr.write(chunk));
child.on("error", (err) =>
  fail(`Failed to start codex-companion runtime: ${err.message}`),
);
child.on("close", (code, signal) => {
  if (signal) {
    fail(`codex-companion terminated by signal ${signal}`);
  }
  process.exit(code ?? 1);
});
