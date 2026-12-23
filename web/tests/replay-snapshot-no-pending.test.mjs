import * as revisions from "../src/shared/sessionRevision";
import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";
import { createSessionWrites } from "./sessionWritesHarness.mjs";

function transpile(relativePath) {
  const source = readFileSync(new URL(`../${relativePath}`, import.meta.url), "utf8");
  return ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
}

function loadDispatcher() {
  const sandbox = { exports: {}, module: { exports: {} } };
  vm.runInNewContext(transpile("src/services/session/sessionDispatcher.ts"), sandbox, {
    filename: "sessionDispatcher.ts",
  });
  return sandbox.exports.SessionDispatcher;
}

function loadStreamHandler() {
  const sandbox = {
    exports: {},
    module: { exports: {} },
    setTimeout,
    clearTimeout,
    require: (id) => {
      if (id.includes("sessionListMerge")) return { mergeSessionItems: (items) => items };
      if (id.includes("sessionDuration")) return { streamEventTimestamp: (event, fallback) => event.timestamp || fallback };
      if (id.includes("net/error")) return { reportError: () => {} };
      if (id.includes("sessionRevision")) return revisions;
      if (id.includes("streamActivity")) return { noteStreamActivity: () => {} };
      return {};
    },
  };
  vm.runInNewContext(transpile("src/app/realtimeWsSessionStream.ts"), sandbox, {
    filename: "realtimeWsSessionStream.ts",
  });
  return sandbox.exports;
}

test("replay-snapshot-no-pending", async () => {
  // 1) 批帧展开：只有 reset 快照里的单个事件带 `_replay`；活批帧/单事件帧不带。
  const SessionDispatcher = loadDispatcher();
  const dispatcher = new SessionDispatcher(() => "home");
  const singles = [];
  dispatcher.subscribeEvents((event) => {
    if (event.type === "session.stream") singles.push(event.payload);
  });

  dispatcher.emitDecrypted(
    "session.stream",
    "s1",
    { reset: true, events: [{ type: "tool_call_update" }, { type: "message_chunk" }] },
    {},
  );
  assert.equal(singles.length, 2);
  for (const payload of singles) {
    assert.equal(payload._replay, true, "reset 快照的每个事件都必须带重放标记");
    assert.equal("reset" in payload, false);
    assert.equal("events" in payload, false);
    assert.equal(payload._nodeId, "home");
  }

  singles.length = 0;
  dispatcher.emitDecrypted("session.stream", "s1", { events: [{ type: "message_chunk" }] }, {});
  assert.equal(singles.length, 1);
  assert.notEqual(singles[0]._replay, true, "不带 reset 的批帧是活增量，不能打重放标记");

  singles.length = 0;
  dispatcher.emitDecrypted("session.stream", "s1", { event: { type: "message_chunk" } }, {});
  assert.equal(singles.length, 1);
  assert.notEqual(singles[0]._replay, true, "单事件帧不能打重放标记");

  // 2) 消费端：重放事件不置 pending；活事件照旧置。message_done/error 永不置。
  const { createRealtimeWsSessionStreamHandler } = loadStreamHandler();
  const ref = (current) => ({ current });
  const calls = { append: [], mark: [], done: [], bumps: 0 };
  const shared = { pendingBySessionRef: ref({}), sessionCacheRef: ref({}) };
  const ctx = {
    refs: {
      currentRootIdRef: ref("root"),
      currentRootNodeIdRef: ref("home"),
      pendingBySessionRef: shared.pendingBySessionRef,
      sessionCacheRef: shared.sessionCacheRef,
    },
    setters: {
      setCodexRateLimitsRefreshToken: (update) => update(0),
      setMultiProjectSessionGroups: (update) => update([]),
sessionWrites: createSessionWrites({ read: () => [], write: () => {} }),
    },
    actions: {
      appendAgentChunkForSession: (...args) => calls.append.push(args),
      appendCompactNoticeForSession: () => {},
      appendPlanUpdateForSession: () => {},
      appendThoughtChunkForSession: () => {},
      appendTodoUpdateForSession: () => {},
      appendToolCallForSession: () => {},
      attachContextWindowToLatestAssistant: () => {},
      bumpCacheVersion: () => { calls.bumps += 1; },
      getNodeIdForRoot: () => "home",
      playNotificationSound: () => {},
      markSessionPending: (...args) => calls.mark.push(args),
      resolveRootForSessionKey: () => null,
    },
    values: {
      rootSessionKey: (root, key) => `home::${root}::${key}`,
      t: (key) => key,
    },
  };
  const handler = createRealtimeWsSessionStreamHandler(ctx, {
    handleSessionStreamDone: (...args) => calls.done.push(args),
  });

  handler({
    root_id: "root",
    session_key: "s1",
    _nodeId: "home",
    _replay: true,
    event: { type: "tool_call_update", timestamp: new Date().toISOString() },
  });
  assert.deepEqual(calls.mark, [], "已结束回合的重放快照不能点亮「回复中」");

  handler({
    root_id: "root",
    session_key: "s1",
    _nodeId: "home",
    event: { type: "tool_call_update", timestamp: new Date().toISOString() },
  });
  assert.deepEqual(
    calls.mark,
    [["root", "s1"]],
    "订阅后到达的活事件仍然置 pending",
  );

  handler({
    root_id: "root",
    session_key: "s1",
    _nodeId: "home",
    _replay: true,
    event: { type: "message_done", timestamp: new Date().toISOString() },
  });
  assert.equal(calls.mark.length, 1, "message_done 本身不置 pending");

  for (const flags of [{background: true}, {_replay: true}]) {
    for (const type of ["message_chunk", "error"]) {
      handler({root_id: "root", session_key: "s1", _nodeId: "home", ...flags,
        event: {type, data: {content: "tail", message: "late"}}});
    }
  }
  await new Promise(resolve => setTimeout(resolve, 25));
  assert.equal(calls.append.length, 2, "still deliver background and replay content");
  assert.equal(calls.mark.length, 1, "background must not start a new execution");
  assert.deepEqual(calls.done, [], "late errors cannot terminate a different execution");
});