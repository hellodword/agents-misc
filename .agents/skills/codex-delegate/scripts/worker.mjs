import { setImmediate } from "node:timers/promises";
import {
  listen,
  lockThread,
  prepareDirectory,
  saveJob,
  workspaceState,
} from "./jobs.mjs";
import { connect, startThread, turnRequest } from "./runtime.mjs";
import { Turns } from "./turns.mjs";

function reply(message) {
  if (process.connected) process.send(message, () => {});
}

async function run(request) {
  const { jobId, kind, write, background, resumeThreadId, cwd, target } =
    request;
  const directory = workspaceState(cwd);
  const job = {
    jobId,
    kind,
    write,
    background,
    target,
    startedAt: new Date().toISOString(),
    status: "running",
    threadId: resumeThreadId,
    turnStatus: "notStarted",
    cleanup: { status: "notRequested" },
    diagnostics: [],
  };
  let endpoint, lock, client, turns, deadline;
  let accepted = false;
  let finishing = false;
  const cancelled = Promise.withResolvers();

  function workerError(action, error) {
    const message = `${action}: ${error.message}`;
    job.workerError ??= message;
    if (!job.diagnostics.includes(message)) job.diagnostics.push(message);
  }

  function publish() {
    try {
      saveJob(directory, job);
    } catch (error) {
      if (!accepted) throw error;
      workerError("Could not persist delegate state", error);
      if (job.status === "running") {
        // Notifications arrive outside the main request's try/catch. Do not
        // abandon a running turn if its progress record becomes unwritable.
        cancel("state unavailable");
      } else {
        // History may be unavailable while the active directory still works.
        try {
          saveJob(directory, job);
        } catch (error) {
          workerError("Could not save the final job record", error);
        }
      }
    }
  }

  function cancel(reason) {
    if (finishing || job.cancelReason || job.status !== "running") return;
    job.cancelReason = reason;
    if (accepted && !job.workerError) publish();
    cancelled.resolve();
    // Bound an unresponsive startup, interrupt or cleanup RPC. Ordinary
    // long-running turns have no execution deadline.
    deadline = setTimeout(() => {
      job.error =
        "Cancellation deadline reached before the runtime confirmed the outcome.";
      closeWorker();
      process.exit(1);
    }, 20000);
  }

  function finish() {
    if (!accepted || job.status !== "running") return;
    const final = turns?.main?.final;
    if (final) {
      job.turnStatus = final.status;
      job.rawOutput = turns.review ?? turns.output ?? "";
      if (final.error?.message) job.error = final.error.message;
      job.status = final.status === "interrupted" ? "cancelled" : final.status;
    } else if (job.turnStatus === "notStarted") {
      job.status = job.cancelReason ? "cancelled" : "failed";
      if (job.cancelReason) job.cleanup.status = "confirmed";
    } else {
      job.status = "unconfirmed";
      job.turnStatus = "unconfirmed";
      job.cleanup.status = "unconfirmed";
      job.error ??=
        "Turn completion and command cleanup could not be confirmed.";
    }
    if (job.cancelReason && final && job.cleanup.status === "notRequested")
      job.cleanup.status = "unconfirmed";
    delete job.control;
    delete job.activity;
    job.finishedAt = new Date().toISOString();
    try {
      lock?.confirm(job);
    } catch (error) {
      workerError("Could not record thread ownership", error);
    }
    publish();
  }

  function closeWorker() {
    clearTimeout(deadline);
    try {
      finish();
    } finally {
      try {
        lock?.release();
      } finally {
        endpoint?.close();
      }
      // A foreground observer can still receive the actual outcome if the
      // state directory itself disappeared. Other observers fail closed.
      if (accepted && job.workerError) {
        // Failed transport shutdown can leave live handles. Flush any
        // foreground outcome before exiting the dedicated worker.
        if (process.connected)
          process.send({ outcome: job }, () => process.exit(1));
        else process.exit(1);
      } else if (process.connected) process.disconnect();
    }
  }

  process.on("message", ({ reason }) => cancel(reason));
  const disconnected = () => cancel("launcher disconnected");
  if (!background) process.on("disconnect", disconnected);
  for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"])
    process.on(signal, () => cancel(signal));

  try {
    prepareDirectory(directory);
    if (resumeThreadId)
      lock = lockThread(directory, resumeThreadId, true, write);
    endpoint = await listen(jobId, cancel);
    job.control = endpoint.path;
    publish();
    accepted = true;
    reply({ jobId });
    await setImmediate();
    if (job.cancelReason) return;

    client = await connect(cwd);
    if (job.cancelReason) return;
    turns = new Turns(client, job, publish);
    await startThread(client, request, job, (threadId) => {
      if (!resumeThreadId && kind === "task")
        lock = lockThread(directory, threadId, false, write);
      job.threadId = threadId;
      publish();
    });
    if (job.cancelReason) return;
    const [method, params] = turnRequest(request, job.threadId);
    await setImmediate();
    if (job.cancelReason) return;

    // From this point a lost response may hide an already running turn.
    job.turnStatus = "unconfirmed";
    let response;
    try {
      response = await client.request(method, params);
    } catch (error) {
      if (error.rpcCode != null) job.turnStatus = "notStarted";
      throw error;
    }
    turns.accept(response);
    await Promise.race([
      turns.main.done.promise,
      cancelled.promise,
      client.exitPromise,
    ]);
    if (job.cancelReason || turns.main.final?.status === "interrupted")
      await turns.cancel();
    else if (!turns.main.final)
      throw (
        client.exitError ??
        new Error("App-server connection closed before turn completion.")
      );
  } catch (error) {
    job.error = error.message;
    if (!accepted) reply({ error: job.error });
  } finally {
    finishing = true;
    process.off("disconnect", disconnected);
    // A published terminal record permits immediate resume. Keep the lock
    // and running state together until the previous runtime has exited.
    try {
      if (client) await client.close();
    } catch (error) {
      workerError("Could not close app-server", error);
      job.cleanup.status = "unconfirmed";
    } finally {
      closeWorker();
    }
  }
}

process.once("message", (request) => {
  run(request).catch((error) => {
    reply({ error: error.message });
    process.exitCode = 1;
    if (process.connected) process.disconnect();
  });
});
