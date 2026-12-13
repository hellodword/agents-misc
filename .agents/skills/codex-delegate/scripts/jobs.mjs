import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer } from "node:net";
import { homedir } from "node:os";
import { join, resolve } from "node:path";

function digest(value) {
  return createHash("sha256").update(value).digest("hex");
}

export function workspaceState(root) {
  const base =
    process.env.CODEX_DELEGATE_STATE_DIR ||
    join(
      process.env.XDG_STATE_HOME || join(homedir(), ".local", "state"),
      "codex-delegate",
    );
  return resolve(base, digest(root));
}

function pending(job) {
  return (
    job.status === "running" ||
    job.status === "unconfirmed" ||
    job.cleanup.status === "unconfirmed"
  );
}

export function prepareDirectory(directory) {
  for (const part of ["jobs", "threads"]) {
    mkdirSync(join(directory, part), { recursive: true, mode: 0o700 });
  }
}

export function saveJob(directory, job) {
  const name = `${job.jobId}.json`;
  const path = join(directory, "jobs", name);
  // One writer per job. Replace the active record atomically. Only a
  // confirmed outcome can then move into independently removable history.
  writeFileSync(`${path}.tmp`, JSON.stringify(job), { mode: 0o600 });
  if (pending(job) || job.workerError) {
    renameSync(`${path}.tmp`, path);
  } else {
    // Keep the active record in place until history is durable enough for
    // readers. If archiving fails the worker can still publish to jobs/.
    mkdirSync(join(directory, "history"), { recursive: true, mode: 0o700 });
    renameSync(`${path}.tmp`, join(directory, "history", name));
    rmSync(path, { force: true });
  }
}

function readJob(directory, jobId) {
  if (!/^[\w-]+$/.test(jobId)) throw new Error("Invalid job ID.");
  // Records only move in this direction, so a concurrent rename is safe.
  for (const part of ["jobs", "history"]) {
    try {
      return JSON.parse(
        readFileSync(join(directory, part, `${jobId}.json`), "utf8"),
      );
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
  }
  throw new Error(`Unknown job ${jobId} in this workspace.`);
}

function jobIds(directory, all) {
  const ids = new Set();
  for (const part of all ? ["jobs", "history"] : ["jobs"]) {
    try {
      for (const name of readdirSync(join(directory, part))) {
        if (name.endsWith(".json")) ids.add(name.slice(0, -5));
      }
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
  }
  return ids;
}

export function lockThread(directory, threadId, resume, write) {
  const path = join(directory, "threads", digest(threadId));
  const fresh = "Start a fresh task with the necessary context.";
  const missing = `No delegated turn for ${threadId} in this workspace. ${fresh}`;
  let fd;
  try {
    fd = openSync(path, resume ? "r+" : "wx+", 0o600);
  } catch (error) {
    if (resume && error.code === "ENOENT") throw new Error(missing);
    throw error;
  }
  try {
    // flock locks the shared open file description. The worker keeps it open
    // across startup, execution and cancellation, including after flock exits.
    const lock = spawnSync("flock", ["-n", "3"], {
      stdio: ["ignore", "ignore", "pipe", fd],
    });
    if (lock.error) throw lock.error;
    if (lock.status !== 0) {
      throw new Error(
        lock.stderr.toString().trim() ||
          `Thread ${threadId} already has an active job.`,
      );
    }

    if (resume) {
      for (const id of jobIds(directory, false)) {
        const job = readJob(directory, id);
        if (job.threadId === threadId && pending(job)) {
          throw new Error(
            `Cannot confirm that thread ${threadId} is idle. ${fresh}`,
          );
        }
      }
      const record = readFileSync(fd, "utf8");
      if (!record) throw new Error(missing);
      const prior = JSON.parse(record);
      if (prior.threadId !== threadId) throw new Error(missing);
      if (prior.write !== write)
        throw new Error(`Read/write mode mismatch for ${threadId}. ${fresh}`);
    }
    return {
      confirm(job) {
        if (!resume && job.turnId && !pending(job))
          writeFileSync(fd, JSON.stringify({ threadId, write }));
      },
      release() {
        closeSync(fd);
      },
    };
  } catch (error) {
    closeSync(fd);
    throw error;
  }
}

export async function listen(jobId, cancel) {
  const base = process.env.XDG_RUNTIME_DIR;
  const prefix = join(base || "/tmp", "delegate-");
  const dir = mkdtempSync(
    Buffer.byteLength(prefix) <= 80 ? prefix : "/tmp/delegate-",
  );
  const path = join(dir, "control");
  const server = createServer((socket) => {
    socket.on("error", () => socket.destroy());
    socket.setTimeout(2000, () => socket.destroy());
    // Verify identity before acting. Observers wait for the actual outcome
    // in the atomic record, independently of this control connection.
    let message = "";
    socket.setEncoding("utf8").on("data", (data) => {
      message += data;
      if (message.length < jobId.length + 1) return;
      if (message.slice(1) !== jobId) return socket.destroy();
      if (message[0] === "C") cancel("explicit");
      socket.end(jobId);
    });
  });
  const close = () => {
    server.close();
    rmSync(dir, { recursive: true, force: true });
  };
  try {
    await new Promise((resolve, reject) => {
      server.once("error", reject);
      server.listen(path, resolve);
    });
    return { path, close };
  } catch (error) {
    close();
    throw error;
  }
}

function contact(job, cancel) {
  return new Promise((resolve) => {
    const socket = createConnection(job.control);
    let reply = "";
    socket.on("connect", () => socket.write((cancel ? "C" : "?") + job.jobId));
    socket.on("data", (data) => (reply += data));
    socket.on("error", () => socket.destroy());
    socket.setTimeout(2000, () => socket.destroy());
    socket.on("close", () => resolve(reply === job.jobId));
  });
}

export async function observe(directory, jobId, cancel = false) {
  let job = readJob(directory, jobId);
  if (job.status === "running") {
    const responded = await contact(job, cancel);
    job = readJob(directory, jobId);
    if (!responded && job.status === "running") {
      // The worker is the sole writer. A transient observation failure must
      // never overwrite a later, authoritative completion.
      job.status = "unconfirmed";
      job.turnStatus = "unconfirmed";
      job.cleanup = { status: "unconfirmed" };
      job.error =
        "Worker unavailable. Turn completion and command cleanup could not be confirmed.";
    }
  }
  delete job.control;
  return job;
}

export async function listJobs(directory, all) {
  const jobs = [];
  for (const id of jobIds(directory, all)) {
    const record = await observe(directory, id);
    delete record.rawOutput;
    if (all || pending(record) || record.workerError) jobs.push(record);
  }
  return jobs.sort((a, b) => b.startedAt.localeCompare(a.startedAt));
}
