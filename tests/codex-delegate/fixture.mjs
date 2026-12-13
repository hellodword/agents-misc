import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath } from "node:url";

const cli = fileURLToPath(
  new URL(
    "../../.agents/skills/codex-delegate/scripts/delegate.mjs",
    import.meta.url,
  ),
);

export async function eventually(probe) {
  const end = Date.now() + 15000;
  while (Date.now() < end) {
    const result = await probe();
    if (result) return result;
    await delay(50);
  }
  assert.fail(`Timed out waiting for ${probe}`);
}

export function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), "delegate-test-"));
  const cwd = join(root, "work");
  const env = {
    HOME: root,
    CODEX_HOME: join(root, "codex"),
    XDG_STATE_HOME: join(root, "state"),
    XDG_RUNTIME_DIR: join(root, "runtime"),
    PATH: process.env.PATH,
    LANG: "C.UTF-8",
    DO_NOT_TRACK: "1",
  };
  for (const dir of [cwd, env.CODEX_HOME, env.XDG_RUNTIME_DIR]) mkdirSync(dir);
  execFileSync("git", ["init", "-q"], { cwd, env });

  function start(args, input = "") {
    const child = spawn(process.execPath, [cli, ...args, "--json"], {
      env,
      cwd,
    });
    child.stdin.end(input);
    let stdout = "";
    let stderr = "";
    child.stdout.setEncoding("utf8").on("data", (text) => (stdout += text));
    child.stderr.setEncoding("utf8").on("data", (text) => (stderr += text));
    const result = new Promise((resolve, reject) => {
      child.on("error", reject);
      child.on("close", (code, signal) =>
        resolve({ code, signal, stdout, stderr }),
      );
    });
    return { child, result };
  }

  async function run(args, input, expected = 0) {
    const { code, stdout, stderr } = await start(args, input).result;
    assert.equal(code, expected, `${args}: ${stdout} ${stderr}`);
    return JSON.parse(stdout);
  }

  t.after(async () => {
    try {
      const jobs = await run(["status"]);
      for (const job of jobs) {
        if (job.status === "running") await start(["cancel", job.jobId]).result;
      }
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });
  return { root, cwd, env, start, run, cli };
}
