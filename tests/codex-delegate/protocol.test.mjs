import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  readdirSync,
  rmSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import test from "node:test";
import { eventually, fixture } from "./fixture.mjs";

function protocol(t, scenario) {
  const rig = fixture(t);
  const { root, env } = rig;
  const codex = join(root, "codex-cli");
  mkdirSync(codex);
  const executable = join(codex, "codex");
  // Use a private bin directory so the real CLI remains available to other tests.
  env.PATH = `${codex}:${env.PATH}`;
  env.SCENARIO = scenario;
  env.GATE = join(root, "release");
  env.TRACE = join(root, "requests");
  writeFileSync(env.TRACE, "");
  copyFileSync(new URL("./app-server.mjs", import.meta.url), executable);
  chmodSync(executable, 0o700);
  const calls = (method) =>
    readFileSync(env.TRACE, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line))
      .filter((call) => call.method === method);
  async function background(kind = "task") {
    const args =
      kind === "task" ? ["task"] : ["review", "--scope", "working-tree"];
    const { jobId } = await rig.run(
      [...args, "--background"],
      kind === "task" ? "job" : "",
    );
    await eventually(async () => (await rig.run(["status", jobId])).turnId);
    return jobId;
  }
  return { ...rig, calls, background };
}

test("capability checks follow the effective provider, pagination and hidden model support", async (t) => {
  const { run, calls } = protocol(t, "success");
  const original = await run(["task"], "initial");
  assert.equal(original.rawOutput, "response");
  assert.equal(calls("model/list").length, 0);
  const first = calls("turn/start")[0].params;
  assert.equal(first.effort, undefined);
  assert.equal(first.serviceTierForTurn, undefined);
  const args = ["task", "--resume-thread", original.threadId];
  const unsupported = await run([...args, "--effort", "bad-effort"], "", 1);
  assert.match(unsupported.error, /new-effort/);
  assert.equal(unsupported.turnStatus, "notStarted");
  const accepted = await run([
    ...args,
    "--effort",
    "new-effort",
    "--service-tier",
    "test-tier",
  ]);
  assert.equal(accepted.rawOutput, "response");
  const request = calls("turn/start").at(-1).params;
  assert.equal(request.effort, "new-effort");
  assert.equal(request.serviceTierForTurn, "test-tier");
  assert.equal(request.serviceTier, undefined);
  const unknown = await run(
    ["task", "--model", "custom", "--effort", "custom-effort"],
    "check",
  );
  assert.match(unknown.diagnostics.join(" "), /custom/);
  assert.equal(calls("turn/start").at(-1).params.effort, "custom-effort");
});

for (const scenario of ["bootstrap", "start-race"]) {
  test(`cancellation during ${scenario} stays pending until startup resolves`, async (t) => {
    const { run, start, env, calls } = protocol(t, scenario);
    const { jobId } = await run(["task", "--background"], "pending");
    const booting = scenario === "bootstrap";
    await eventually(
      () => calls(booting ? "thread/start" : "turn/start").length,
    );
    const cancel = start(["cancel", jobId]);
    await eventually(async () => (await run(["status", jobId])).cancelReason);
    writeFileSync(env.GATE, "ready");
    const outcome = JSON.parse((await cancel.result).stdout);
    assert.equal(outcome.status, "cancelled");
    if (booting) {
      assert.equal(outcome.turnStatus, "notStarted");
      assert.equal(calls("turn/start").length, 0);
    } else {
      assert.equal(outcome.turnStatus, "interrupted");
      assert.equal(calls("turn/interrupt")[0].params.turnId, outcome.turnId);
    }
  });

  test(`launcher loss and failed ${scenario} response preserve the dispatch boundary`, async (t) => {
    const { run, start, env, calls } = protocol(t, scenario);
    const booting = scenario === "bootstrap";
    const cli = start(["task"], "pending");
    await eventually(
      () => calls(booting ? "thread/start" : "turn/start").length,
    );
    const [job] = await run(["status"]);
    cli.child.kill("SIGKILL");
    await cli.result;
    await eventually(
      async () => (await run(["status", job.jobId])).cancelReason,
    );
    writeFileSync(env.GATE, "disconnect");
    const outcome = await run(
      ["status", job.jobId, "--wait"],
      "",
      booting ? 0 : 1,
    );
    assert.equal(outcome.turnStatus, booting ? "notStarted" : "unconfirmed");
    assert.equal(outcome.cleanup.status, booting ? "confirmed" : "unconfirmed");
    if (booting) assert.equal(calls("turn/start").length, 0);
  });
}

test("only a spawned descendant's commands and the owner's commands are terminated", async (t) => {
  const { run, calls, background } = protocol(t, "descendant");
  const job = await run(["cancel", await background()]);
  assert.equal(job.cleanup.status, "confirmed");
  assert.deepEqual(
    new Set(
      calls("thread/backgroundTerminals/terminate").map((call) => call.params),
    ),
    new Set([
      { threadId: job.threadId, processId: "mine-process" },
      { threadId: "child", processId: "child-process" },
    ]),
  );
  assert.deepEqual(
    calls("turn/interrupt")
      .map((call) => call.params.turnId)
      .sort(),
    [job.turnId, "child-turn"].sort(),
  );
});

test("an unowned terminal remains untouched and is reported separately from turn status", async (t) => {
  const { run, calls, background } = protocol(t, "unknown");
  const job = await run(["cancel", await background()], "", 1);
  assert.equal(job.turnStatus, "interrupted");
  assert.equal(job.cleanup.status, "unconfirmed");
  assert.equal(calls("thread/backgroundTerminals/terminate").length, 0);
});

test("persistent history can confirm the requested turn, but ephemeral review requires notification", async (t) => {
  const { run, env, background } = protocol(t, "history");
  const job = await run(["cancel", await background()]);
  assert.equal(job.turnStatus, "interrupted");
  env.SCENARIO = "missing";
  const review = await run(["cancel", await background("review")], "", 1);
  assert.equal(review.turnStatus, "unconfirmed");
});

test("natural completion wins an interrupt race, transport loss never implies success", async (t) => {
  const { run, env, background } = protocol(t, "natural");
  const job = await run(["cancel", await background()]);
  assert.equal(job.status, "completed");
  env.SCENARIO = "disconnect";
  const lost = await run(["task"], "job", 1);
  assert.equal(lost.turnStatus, "unconfirmed");
  assert.equal(lost.cleanup.status, "unconfirmed");
  assert.match(
    (await run(["task", "--resume-thread", lost.threadId], "", 1)).error,
    /idle/,
  );
});

test("worker death leaves an unconfirmed observation and blocks competing resume", async (t) => {
  const { run, calls, background } = protocol(t, "hang");
  const id = await background();
  const [call] = calls("turn/start");
  process.kill(call.worker, "SIGKILL");
  const job = await run(["status", id, "--wait"], "", 1);
  assert.equal(job.status, "unconfirmed");
  assert.equal(job.cleanup.status, "unconfirmed");
  assert.match(
    (await run(["task", "--resume-thread", job.threadId], "", 1)).error,
    /idle/,
  );
});

test("loss of the foreground CLI's original parent triggers cancellation", async (t) => {
  const { run, env, cwd, cli } = protocol(t, "hang");
  const parent = spawn(
    process.execPath,
    [
      "-e",
      `
    const child = require("node:child_process").spawn(process.execPath, [${JSON.stringify(cli)}, "task"], {stdio:["pipe","ignore","ignore"]});
    child.stdin.end("work");
  `,
    ],
    { env, cwd },
  );
  let job;
  try {
    job = await eventually(async () =>
      (await run(["status"])).find((job) => job.turnId),
    );
  } finally {
    parent.kill("SIGTERM");
  }
  const stopped = await run(["status", job.jobId, "--wait"]);
  assert.equal(stopped.turnStatus, "interrupted");
  assert.equal(stopped.cancelReason, "launcher exited");
});

test("removing finished results preserves thread ownership and independent active jobs", async (t) => {
  const { run, root, env, background } = protocol(t, "success");
  env.CODEX_DELEGATE_STATE_DIR = join(root, "delegate-state");
  const first = await run(["task"], "original");
  env.SCENARIO = "hang";
  const active = await background();
  const [workspace] = readdirSync(env.CODEX_DELEGATE_STATE_DIR);
  const history = join(env.CODEX_DELEGATE_STATE_DIR, workspace, "history");
  rmSync(history, { recursive: true });
  assert.match(
    (await run(["result", first.jobId], "", 1)).error,
    /Unknown job/,
  );
  assert.equal((await run(["status", active])).status, "running");
  assert.equal((await run(["cancel", active])).turnStatus, "interrupted");
  env.SCENARIO = "success";
  const args = ["task", "--resume-thread", first.threadId];
  assert.match((await run([...args, "--write"], "", 1)).error, /mode mismatch/);
  const next = await run(args);
  assert.equal(next.threadId, first.threadId);
  assert.equal(next.status, "completed");
});

test("a foreground CLI already adopted by init cannot start work", async (t) => {
  const { env, run, calls } = protocol(t, "success");
  // Model adoption before module load independently of the test host's subreaper.
  env.NODE_OPTIONS = "--import=data:text/javascript,process.ppid=1";
  const result = await run(["task"], "job", 1);
  assert.match(result.error, /launcher/);
  assert.equal(calls("turn/start").length, 0);
});

test("an unavailable history directory preserves the outcome and releases thread ownership", async (t) => {
  const { root, env, run } = protocol(t, "success");
  const state = join(root, "delegate-state");
  env.CODEX_DELEGATE_STATE_DIR = state;
  await run(["task"], "first");
  const [workspace] = readdirSync(state);
  const history = join(state, workspace, "history");
  rmSync(history, { recursive: true });
  writeFileSync(history, "blocked");
  const failed = await run(["task"], "second", 1);
  assert.equal(failed.turnStatus, "completed");
  assert.equal(failed.rawOutput, "response");
  assert.match(failed.workerError, /persist/);
  assert.deepEqual(await run(["result", failed.jobId], "", 1), failed);
  rmSync(history);
  const resumed = await run(["task", "--resume-thread", failed.threadId]);
  assert.equal(resumed.threadId, failed.threadId);
});
