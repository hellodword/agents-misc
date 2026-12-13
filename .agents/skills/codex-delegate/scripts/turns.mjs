import { setTimeout as delay } from "node:timers/promises";
import { pages } from "./runtime.mjs";

function owner(threadId, turnId) {
  return {
    threadId,
    turnId,
    commands: new Map(),
    done: Promise.withResolvers(),
  };
}

function terminal(turn) {
  return ["completed", "failed", "interrupted"].includes(turn?.status);
}

// Notifications may precede the response that identifies their owner. Only
// admit events for the returned turn and threads explicitly spawned by it.
export class Turns {
  constructor(client, job, publish) {
    this.client = client;
    this.job = job;
    this.publish = publish;
    this.owners = new Map();
    this.pending = new Map();
    client.setNotificationHandler(({ method, params }) => {
      if (method === "warning" && params.message) {
        if (!job.diagnostics.includes(params.message))
          job.diagnostics.push(params.message);
      }
      if (
        ![
          "turn/started",
          "turn/completed",
          "item/started",
          "item/completed",
        ].includes(method)
      )
        return;
      const thread = this.owners.get(params.threadId);
      if (thread) this.record(thread, method, params);
      else {
        const events = this.pending.get(params.threadId) ?? [];
        events.push([method, params]);
        this.pending.set(params.threadId, events);
      }
    });
  }

  register(thread) {
    this.owners.set(thread.threadId, thread);
    for (const event of this.pending.get(thread.threadId) ?? [])
      this.record(thread, ...event);
    this.pending.delete(thread.threadId);
  }

  accept(response) {
    const { job } = this;
    if (
      !response.turn?.id ||
      (response.reviewThreadId && response.reviewThreadId !== job.threadId)
    ) {
      throw new Error("Codex did not confirm the requested turn identity.");
    }
    job.turnId = response.turn.id;
    job.turnStatus = "inProgress";
    this.main = owner(job.threadId, job.turnId);
    this.register(this.main);
    this.publish();
  }

  record(thread, method, { turn, turnId, item }) {
    if (method === "turn/started") {
      if (thread !== this.main) {
        thread.turnId = turn.id;
        thread.done = Promise.withResolvers();
        thread.final = undefined;
      } else if (
        this.job.kind === "review" &&
        turn.rootTurnId === thread.turnId
      ) {
        // Native review runs an inner turn, but reports completion on the
        // outer review/start ID. Only the inner ID interrupts active review.
        thread.inner = turn.id;
      }
    } else if (method === "turn/completed") {
      if (turn.id === thread.turnId) this.complete(thread, turn);
    } else if (
      turnId &&
      (turnId === thread.turnId || turnId === thread.inner)
    ) {
      this.item(thread, item, method === "item/completed");
    }
  }

  complete(thread, turn) {
    if (!terminal(turn)) return;
    for (const item of turn.items ?? [])
      this.item(thread, item, item.status !== "inProgress");
    thread.final = turn;
    thread.done.resolve(turn);
  }

  item(thread, item, completed) {
    if (item.type === "commandExecution") {
      const previous = thread.commands.get(item.id);
      thread.commands.set(item.id, {
        processId: item.processId ?? previous?.processId,
        completed,
      });
    } else if (
      item.type === "collabAgentToolCall" &&
      item.tool === "spawnAgent" &&
      item.senderThreadId === thread.threadId &&
      item.status === "completed"
    ) {
      for (const id of item.receiverThreadIds) {
        if (!this.owners.has(id)) this.register(owner(id));
      }
    }
    if (thread !== this.main) return;
    if (!completed && item.type !== this.job.activity) {
      this.job.activity = item.type;
      this.publish();
    }
    if (
      completed &&
      item.type === "agentMessage" &&
      item.phase !== "commentary"
    ) {
      this.output = item.text;
    }
    if (completed && item.type === "exitedReviewMode")
      this.review = item.review;
  }

  async history(thread) {
    // A spawned thread can start running before the parent gets the receiver
    // ID, and may have no live subscription on this client.
    for await (const turn of pages(this.client, "thread/turns/list", {
      threadId: thread.threadId,
      itemsView: "full",
      sortDirection: "desc",
    })) {
      if (thread !== this.main) {
        for (const item of turn.items ?? [])
          this.item(thread, item, item.status !== "inProgress");
        thread.turnId ??= turn.id;
      }
      if (turn.id === thread.turnId) {
        this.complete(thread, turn);
        if (thread === this.main) break;
      }
    }
  }

  async interrupt(thread) {
    if (thread.final) return;
    if (!thread.turnId) await this.history(thread);
    if (!thread.turnId) throw new Error("No observable turn identity.");
    if (thread.final) return;

    const { threadId } = thread;
    let requested;
    let error;
    for (let attempt = 0; attempt < 10 && !thread.final; attempt++) {
      const turnId = thread.inner ?? thread.turnId;
      if (requested !== turnId) {
        requested = turnId;
        const rpc = this.client
          .request("turn/interrupt", { threadId, turnId })
          .catch((failure) => {
            error = failure;
          });
        await Promise.race([
          rpc,
          thread.done.promise,
          delay(1000, undefined, { ref: false }),
        ]);
      }
      // Acknowledgement of the interrupt request is not proof of completion.
      if (!thread.final)
        await Promise.race([
          thread.done.promise,
          delay(300, undefined, { ref: false }),
        ]);
      if (!thread.final && (this.job.kind === "task" || thread !== this.main)) {
        try {
          await this.history(thread);
        } catch (failure) {
          error = failure;
        }
      }
    }
    if (!thread.final)
      throw error ?? new Error("No confirmed turn completion.");
  }

  async cleanCommands(thread) {
    const { threadId, commands } = thread;
    const list = () =>
      pages(this.client, "thread/backgroundTerminals/list", { threadId });
    const matches = [];
    const unknown = new Set();
    for await (const entry of list()) {
      const command = commands.get(entry.itemId);
      if (
        command &&
        entry.processId &&
        (!command.processId || command.processId === entry.processId)
      ) {
        matches.push({
          threadId,
          itemId: entry.itemId,
          processId: entry.processId,
        });
      } else {
        unknown.add(entry.itemId);
      }
    }

    // Listing is paginated. Finish discovery before changing the collection.
    for (const match of matches) {
      try {
        const result = await this.client.request(
          "thread/backgroundTerminals/terminate",
          {
            threadId,
            processId: match.processId,
          },
        );
        if (result.terminated) this.job.cleanup.terminated.push(match);
      } catch (error) {
        this.job.diagnostics.push(
          `Terminate ${match.itemId}: ${error.message}`,
        );
        unknown.add(match.itemId);
      }
    }
    for await (const entry of list()) unknown.add(entry.itemId);
    for (const [id, command] of commands) {
      if (
        !command.completed &&
        !command.processId &&
        !matches.some((match) => match.itemId === id)
      )
        unknown.add(id);
    }
    if (unknown.size)
      throw new Error(
        `Cannot verify command ownership or exit for items ${[...unknown].join(", ")}.`,
      );
  }

  async cancel() {
    const { job } = this;
    let confirmed = true;
    job.cleanup = { status: "unconfirmed", terminated: [] };
    for (const thread of this.owners.values()) {
      for (const step of ["interrupt", "cleanCommands"]) {
        try {
          await this[step](thread);
        } catch (error) {
          confirmed = false;
          job.diagnostics.push(
            `${step} on ${thread.threadId}: ${error.message}`,
          );
        }
      }
    }
    if (confirmed) job.cleanup.status = "confirmed";
  }
}
