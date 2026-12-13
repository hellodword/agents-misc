#!/usr/bin/env node
import { fork } from "node:child_process";
import { randomUUID } from "node:crypto";
import { realpathSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { parseArgs } from "node:util";
import { parseStructuredOutput } from "../vendor/codex-companion/scripts/lib/codex.mjs";
import { resolveReviewTarget } from "../vendor/codex-companion/scripts/lib/git.mjs";
import {
  renderNativeReviewResult,
  renderReviewResult,
  renderTaskResult,
} from "../vendor/codex-companion/scripts/lib/render.mjs";
import { resolveWorkspaceRoot } from "../vendor/codex-companion/scripts/lib/workspace.mjs";
import { listJobs, observe, workspaceState } from "./jobs.mjs";
import { setup } from "./runtime.mjs";

const launcher = process.ppid;
const usage = `Usage: node delegate.mjs <command> [--cwd <dir>] [--json]
  setup
  task [--write] [--resume-thread <id>] [--model <id>] [--effort <level>] [--service-tier <tier>] [--background]
  review [--scope auto|working-tree|branch] [--base <ref>] [--model <id>] [--background|--wait]
  adversarial-review [review options]
  status [--all] | status <job-id> [--wait]
  result <job-id>
  cancel <job-id>
Supply task instructions and optional adversarial-review focus via stdin.`;

function parse(kind, args) {
  const flag = { type: "boolean" };
  const value = { type: "string" };
  const start = { model: { ...value, short: "m" }, background: flag };
  const review = { ...start, wait: flag, scope: value, base: value };
  const commands = {
    setup: {},
    task: {
      ...start,
      write: flag,
      "resume-thread": value,
      effort: value,
      "service-tier": value,
    },
    review,
    "adversarial-review": review,
    status: { all: flag, wait: flag },
    result: {},
    cancel: {},
  };
  if (!Object.hasOwn(commands, kind)) throw new Error(usage);
  const { values, positionals } = parseArgs({
    args,
    allowPositionals: ["status", "result", "cancel"].includes(kind),
    options: { cwd: { ...value, short: "C" }, json: flag, ...commands[kind] },
  });
  for (const [key, option] of Object.entries(values)) {
    if (typeof option === "string" && !option.trim())
      throw new Error(`--${key} needs a value.`);
  }
  if (values.background && values.wait)
    throw new Error("Choose --background or --wait.");
  if (
    positionals.length > 1 ||
    (kind === "status" && values.all && positionals.length)
  )
    throw new Error(usage);
  if (
    ["result", "cancel"].includes(kind) ||
    (kind === "status" && values.wait)
  ) {
    if (!positionals.length) throw new Error(`${kind} requires a job ID.`);
  }
  return { ...values, id: positionals[0] };
}

async function readInput() {
  if (process.stdin.isTTY) return "";
  process.stdin.setEncoding("utf8");
  let input = "";
  for await (const chunk of process.stdin) input += chunk;
  return input.trim();
}

async function launch(request, json) {
  const { background, jobId } = request;
  // PID 1 may already have adopted an orphan before this module loaded.
  if (!background && (launcher <= 1 || launcher !== process.ppid)) {
    throw new Error(
      "Foreground task has no observable launcher. Start it from a waiting process or explicitly choose --background.",
    );
  }
  const worker = fork(new URL("./worker.mjs", import.meta.url), [], {
    detached: true,
    stdio: ["ignore", "ignore", "ignore", "ipc"],
  });
  const accepted = Promise.withResolvers();
  const exited = Promise.withResolvers();
  worker.on("error", accepted.reject);
  let fallback;
  worker.on("message", (message) => {
    if (message.outcome) {
      fallback = message.outcome;
      return;
    }
    if (message.error) accepted.reject(new Error(message.error));
    else accepted.resolve();
  });
  worker.once("close", () => {
    accepted.reject(new Error("Worker exited before accepting the job."));
    exited.resolve();
  });

  const send = (message) => {
    if (worker.connected)
      worker.send(message, (error) => {
        if (error && message === request) {
          accepted.reject(error);
          if (worker.connected) worker.disconnect();
        }
      });
  };
  send(request);
  let monitor;
  if (!background) {
    for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"])
      process.on(signal, () => send({ reason: signal }));
    monitor = setInterval(() => {
      if (process.ppid !== launcher) {
        clearInterval(monitor);
        send({ reason: "launcher exited" });
      }
    }, 250);
  }

  try {
    await accepted.promise;
    if (background) {
      if (worker.connected) worker.disconnect();
      worker.unref();
      return { jobId, status: "running" };
    }
    if (!json) console.error(`Codex ${request.kind} job ${jobId}`);
    await exited.promise;
    return fallback ?? (await observe(workspaceState(request.cwd), jobId));
  } finally {
    clearInterval(monitor);
  }
}

async function waitForJob(directory, jobId, cancel) {
  const end = Date.now() + (cancel ? 25000 : 240000);
  let job = await observe(directory, jobId, cancel);
  while (job.status === "running") {
    if (Date.now() >= end) return { ...job, waitTimedOut: true };
    await delay(250);
    job = await observe(directory, jobId);
  }
  return job;
}

function summary(job) {
  const state = [job.jobId, job.kind, job.status, job.activity];
  if (job.turnStatus)
    state.push(`turn=${job.turnStatus}`, `cleanup=${job.cleanup.status}`);
  if (job.threadId) state.push(`thread=${job.threadId}`);
  if (job.waitTimedOut) state.push("observation timed out");
  return state.filter(Boolean).join(" ");
}

function render(job) {
  if (job.status === "running") return `${summary(job)}\n`;
  const meta = { targetLabel: job.target?.label };
  if (job.kind === "review") {
    return renderNativeReviewResult(
      {
        status: job.status === "completed" ? 0 : 1,
        stdout: job.rawOutput ?? "",
        stderr: job.error ?? "",
      },
      { ...meta, reviewLabel: "Review" },
    );
  }
  if (job.kind === "adversarial-review") {
    return renderReviewResult(
      parseStructuredOutput(job.rawOutput, { failureMessage: job.error }),
      {
        ...meta,
        reviewLabel: "Adversarial Review",
      },
    );
  }
  const body = renderTaskResult({
    rawOutput: job.rawOutput,
    failureMessage: job.error ?? summary(job),
  });
  return job.threadId ? `${body}\nCodex thread ID: ${job.threadId}\n` : body;
}

async function main(kind, options) {
  const cwd = realpathSync(
    resolveWorkspaceRoot(realpathSync(options.cwd ?? process.cwd())),
  );
  const directory = workspaceState(cwd);
  const {
    id,
    json,
    model,
    scope,
    base,
    effort,
    background = false,
    write = false,
  } = options;
  const print = (data, text) => console.log(json ? JSON.stringify(data) : text);
  if (kind === "setup") {
    const report = await setup(cwd);
    print(report, `${report.cli}\n${report.auth}`);
    if (!report.ready) process.exitCode = 1;
    return;
  }
  if (kind === "status" && !id) {
    const jobs = await listJobs(directory, options.all);
    print(
      jobs,
      jobs.map(summary).join("\n") || "No matching jobs in this workspace.",
    );
    return;
  }
  let job;
  if (id) {
    job =
      options.wait || kind === "cancel"
        ? await waitForJob(directory, id, kind === "cancel")
        : await observe(directory, id);
  } else {
    const prompt = await readInput();
    const resumeThreadId = options["resume-thread"];
    if (kind === "task" && !resumeThreadId && !prompt)
      throw new Error("Supply task instructions on stdin.");
    if (kind === "review" && prompt)
      throw new Error("Use adversarial-review to supply focus text on stdin.");
    const target =
      kind === "task" ? undefined : resolveReviewTarget(cwd, { scope, base });
    job = await launch(
      {
        cwd,
        kind,
        jobId: randomUUID(),
        background,
        prompt,
        target,
        model,
        write,
        resumeThreadId,
        effort,
        serviceTier: options["service-tier"],
      },
      json,
    );
    if (background) {
      print(job, `Started ${kind} job ${job.jobId}.`);
      return;
    }
  }

  if (json) console.log(JSON.stringify(job));
  else {
    for (const diagnostic of job.diagnostics) console.error(diagnostic);
    if (job.error) console.error(job.error);
    if (
      kind !== "status" &&
      kind !== "cancel" &&
      (job.status !== "completed" || job.cleanup.status === "unconfirmed")
    ) {
      console.error(summary(job));
    }
    if (kind === "cancel" || kind === "status") console.log(summary(job));
    else process.stdout.write(render(job));
  }
  if (
    job.workerError ||
    job.status === "unconfirmed" ||
    job.cleanup.status === "unconfirmed" ||
    (kind === "cancel" && job.waitTimedOut) ||
    (!["status", "cancel"].includes(kind) && job.status !== "completed")
  )
    process.exitCode = 1;
}

const [kind, ...args] = process.argv.slice(2);
if (kind === "--help" || kind === "-h") console.log(usage);
else {
  let options;
  try {
    options = parse(kind, args);
    await main(kind, options);
  } catch (error) {
    if (options?.json) console.log(JSON.stringify({ error: error.message }));
    else console.error(error.message);
    process.exitCode = options ? 1 : 2;
  }
}
