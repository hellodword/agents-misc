import assert from "node:assert/strict";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import test from "node:test";
import { zstdDecompressSync } from "node:zlib";
import { eventually, fixture } from "./fixture.mjs";

async function runtime(t) {
  const rig = fixture(t);
  const requests = [];
  const responses = [];
  const server = createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const data = Buffer.concat(chunks);
    const compressed = req.headers["content-encoding"] === "zstd";
    requests.push(
      JSON.parse((compressed ? zstdDecompressSync(data) : data).toString()),
    );
    const id = `response-${requests.length}`;
    res.writeHead(200, { "Content-Type": "text/event-stream" });
    function event(type, fields) {
      res.write(
        `event: ${type}\ndata: ${JSON.stringify({ type, ...fields })}\n\n`,
      );
    }
    event("response.created", { response: { id, status: "in_progress" } });
    const reply = responses.shift();
    if (reply === undefined) return;
    const item =
      typeof reply === "string"
        ? {
            id: `message-${id}`,
            type: "message",
            role: "assistant",
            content: [{ type: "output_text", text: reply }],
          }
        : reply;
    event("response.output_item.done", { output_index: 0, item });
    event("response.completed", {
      response: { id, status: "completed", output: [item] },
    });
    res.end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => {
    server.close();
    server.closeAllConnections();
  });
  writeFileSync(
    join(rig.env.CODEX_HOME, "config.toml"),
    `
model_provider = "fixture"
model = "local-model"
[model_providers.fixture]
name = "Local test provider"
base_url = "http://127.0.0.1:${server.address().port}/v1"
wire_api = "responses"
`,
  );
  return { ...rig, requests, responses };
}

test("task uses runtime defaults and resumes only a recorded workspace thread in the same mode", async (t) => {
  const { run, cwd, root, requests, responses } = await runtime(t);
  const setup = await run(["setup"]);
  assert.equal(setup.ready, true);
  responses.push("original", "continued");
  const first = await run(["task"], "Inspect a file.");
  assert.equal(first.rawOutput, "original");
  assert.equal(requests[0].model, "local-model");
  const resume = ["task", "--resume-thread", first.threadId];
  const other = await run([...resume, "--cwd", root], "", 1);
  assert.match(other.error, /No delegated turn/);
  const mode = await run([...resume, "--write"], "", 1);
  assert.match(mode.error, /mode mismatch/);
  const continued = await run([...resume, "--cwd", join(cwd, ".git", "..")]);
  assert.equal(continued.threadId, first.threadId);
  assert.notEqual(continued.turnId, first.turnId);
  assert.equal(continued.rawOutput, "continued");
  assert.match(
    JSON.stringify(requests.at(-1).input.at(-1)),
    /read_only_contract/,
  );
});

test("native review uses the selected review model and returns rendered findings", async (t) => {
  const { run, requests, responses } = await runtime(t);
  responses.push(
    JSON.stringify({
      findings: [],
      overall_correctness: "patch is correct",
      overall_explanation: "No changes to request.",
      overall_confidence_score: 0.9,
    }),
  );
  const review = await run([
    "review",
    "--scope",
    "working-tree",
    "--model",
    "local-review",
  ]);
  assert.equal(requests.at(-1).model, "local-review");
  assert.match(review.rawOutput, /No changes to request/);
  assert.equal(review.turnStatus, "completed");
  const { jobId } = await run([
    "review",
    "--scope",
    "working-tree",
    "--background",
  ]);
  await eventually(() => requests.length === 2);
  const cancelled = await run(["cancel", jobId]);
  assert.equal(cancelled.turnStatus, "interrupted");
  assert.equal(cancelled.cleanup.status, "confirmed");
});

test("cancellation stops owned real commands, preserves other jobs and permits confirmed resume", async (t) => {
  const { run, start, cwd, requests, responses } = await runtime(t);
  const file = join(cwd, "user-file");
  writeFileSync(file, "existing edits");
  async function command(label, background) {
    const marker = join(cwd, label);
    const count = requests.length;
    responses.push({
      type: "function_call",
      name: "exec_command",
      id: `fc-${label}`,
      call_id: `call-${label}`,
      arguments: JSON.stringify({
        cmd: `echo $$ > ${label}; exec sleep 60`,
        yield_time_ms: 100,
      }),
    });
    const cli = start(
      ["task", "--write", ...(background ? ["--background"] : [])],
      label,
    );
    await eventually(() => existsSync(marker) && requests.length >= count + 2);
    const pid = Number(readFileSync(marker, "utf8"));
    assert.ok(pid > 1);
    const alive = () => {
      try {
        process.kill(pid, 0);
        return true;
      } catch (error) {
        if (error.code === "ESRCH") return false;
        throw error;
      }
    };
    assert.ok(alive());
    return { ...cli, alive };
  }

  const background = await command("background", true);
  const { jobId } = JSON.parse((await background.result).stdout);
  const job = await run(["status", jobId]);
  const resume = ["task", "--write", "--resume-thread", job.threadId];
  assert.match((await run(resume, "", 1)).error, /active job/);
  const viewer = start(["status", jobId, "--wait"]);
  const foreground = await command("foreground", false);
  viewer.child.kill("SIGINT");
  await viewer.result;
  foreground.child.kill("SIGINT");
  const stopped = JSON.parse((await foreground.result).stdout);
  assert.equal(stopped.turnStatus, "interrupted");
  assert.equal(stopped.cleanup.status, "confirmed");
  // An interrupt may already have reaped the command.
  for (const command of stopped.cleanup.terminated) {
    assert.equal(command.threadId, stopped.threadId);
    assert.equal(command.itemId, "call-foreground");
  }
  await eventually(() => !foreground.alive());
  assert.ok(background.alive());

  const cancelled = await run(["cancel", jobId]);
  assert.equal(cancelled.turnStatus, "interrupted");
  assert.equal(cancelled.cleanup.status, "confirmed");
  await eventually(() => !background.alive());
  assert.equal((await run(["cancel", jobId])).turnId, cancelled.turnId);
  assert.deepEqual(await run(["result", jobId], "", 1), cancelled);
  assert.equal(readFileSync(file, "utf8"), "existing edits");
  responses.push("recovered");
  const recovered = await run(resume);
  assert.equal(recovered.rawOutput, "recovered");
  assert.equal(recovered.threadId, job.threadId);
});

test("a killed foreground CLI leaves the worker responsible for cancellation", async (t) => {
  const { run, start, requests } = await runtime(t);
  const { child, result } = start(["task"], "Inspect");
  await eventually(() => requests.length);
  const [active] = await run(["status"]);
  child.kill("SIGKILL");
  await result;
  const stopped = await run(["status", active.jobId, "--wait"]);
  assert.equal(stopped.turnStatus, "interrupted");
  assert.equal(stopped.cleanup.status, "confirmed");
});

test("adversarial review sends the supplied focus and the selected working tree context", async (t) => {
  const { run, cwd, requests, responses } = await runtime(t);
  writeFileSync(join(cwd, "feature.txt"), "new feature flag");
  const expected = {
    verdict: "approve",
    summary: "Looks good",
    findings: [],
    next_steps: [],
  };
  responses.push(JSON.stringify(expected));
  const job = await run(
    ["adversarial-review", "--scope", "working-tree"],
    "Inspect fallback behavior",
  );
  assert.deepEqual(JSON.parse(job.rawOutput), expected);
  const prompt = requests.at(-1).input.at(-1).content[0].text;
  assert.match(prompt, /^<read_only_contract>.+<\/read_only_contract>/s);
  assert.match(prompt, /Inspect fallback behavior/);
  assert.match(prompt, /new feature flag/);
});
