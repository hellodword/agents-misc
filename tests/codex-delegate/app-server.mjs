#!/usr/bin/env node
// Deterministic stdio peer for event orderings and catalog data that cannot
// be controlled via a Responses API provider.
import { randomUUID } from "node:crypto";
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";

const { SCENARIO: scenario, TRACE: trace, GATE: gate } = process.env;
let threadId;
const turnId = randomUUID();
const active = new Map();
const send = (payload) => console.log(JSON.stringify(payload));

async function waitForGate() {
  while (!existsSync(gate)) await delay(20);
  if (readFileSync(gate, "utf8") === "disconnect") process.exit(0);
}

function notify(method, params) {
  send({ method, params });
}

function completed(status = "completed", id = threadId, turn = turnId) {
  notify("turn/completed", { threadId: id, turn: { id: turn, status } });
}

function command(threadId, turnId, itemId, processId) {
  notify("item/started", {
    threadId,
    turnId,
    item: {
      type: "commandExecution",
      id: itemId,
      processId,
      status: "inProgress",
    },
  });
  active.set(threadId, { itemId, processId });
}

for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line);
  appendFileSync(
    trace,
    JSON.stringify({ method, params, worker: process.ppid }) + "\n",
  );
  const reply = (result) => send({ id, result });
  if (method === "initialize") {
    reply({});
  } else if (method === "thread/start" || method === "thread/resume") {
    if (scenario === "bootstrap") await waitForGate();
    threadId = params.threadId ?? randomUUID();
    reply({
      thread: { id: threadId },
      model: params.model ?? "catalogued",
      modelProvider: "active-provider",
    });
  } else if (method === "model/list") {
    const hidden = {
      model: "catalogued",
      hidden: true,
      supportedReasoningEfforts: [{ reasoningEffort: "new-effort" }],
    };
    reply(
      params.cursor === "more" &&
        params.includeHidden &&
        params.modelProvider === "active-provider"
        ? { data: [hidden] }
        : { data: [], nextCursor: "more" },
    );
  } else if (method === "turn/start" || method === "review/start") {
    const turn = { id: turnId, status: "inProgress" };
    notify("turn/started", { threadId, turn });
    completed("completed", threadId, "older");
    if (scenario === "start-race") await waitForGate();
    if (scenario === "success") {
      notify("item/completed", {
        threadId,
        turnId,
        item: { type: "agentMessage", text: "response" },
      });
      completed();
    }
    if (scenario === "descendant") {
      command(threadId, turnId, "mine", "mine-process");
      notify("turn/started", { threadId: "child", turn: { id: "child-turn" } });
      command("child", "child-turn", "child-command", "child-process");
      for (const [tool, receiver] of [
        ["sendInput", "other"],
        ["spawnAgent", "child"],
      ]) {
        notify("item/completed", {
          threadId,
          turnId,
          item: {
            type: "collabAgentToolCall",
            tool,
            senderThreadId: threadId,
            receiverThreadIds: [receiver],
            status: "completed",
          },
        });
      }
    }
    if (scenario === "unknown")
      active.set(threadId, { itemId: "unknown", processId: "do-not-stop" });
    reply({ turn });
    if (scenario === "disconnect") process.exit(0);
  } else if (method === "turn/interrupt") {
    reply({});
    if (scenario !== "history" && scenario !== "missing") {
      completed(
        scenario === "natural" ? "completed" : "interrupted",
        params.threadId,
        params.turnId,
      );
    }
  } else if (method === "thread/turns/list") {
    reply(
      params.cursor
        ? { data: [{ id: turnId, status: "interrupted" }] }
        : { data: [{ id: "older", status: "completed" }], nextCursor: "more" },
    );
  } else if (method === "thread/backgroundTerminals/list") {
    const entry = active.get(params.threadId);
    reply(
      !entry || params.cursor
        ? { data: entry ? [entry] : [] }
        : { data: [], nextCursor: "more" },
    );
  } else if (method === "thread/backgroundTerminals/terminate") {
    const terminated =
      active.get(params.threadId)?.processId === params.processId;
    if (terminated) active.delete(params.threadId);
    reply({ terminated });
  } else if (id != null) {
    send({ id, error: { code: -32601, message: `Unknown method ${method}` } });
  }
}
