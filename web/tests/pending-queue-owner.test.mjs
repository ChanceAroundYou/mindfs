import assert from "node:assert/strict";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";
import { rawReadFileSync, WEB_ROOT } from "./source-map.mjs";
import { createSessionWrites } from "./sessionWritesHarness.mjs";

// pending / queue 的行为合同：
// - pending 的唯一真相是 multiProjectPendingRef / setMultiProjectSessionPending，列表项
//   只被盖章 updated_at；
// - markSessionPending 必须幂等（流式每 chunk 调一次，不能每帧都写列表与 bump 版本）；
// - 列表盖章只在 currentRootId 命中时发生（切根后不能给旧根的列表项续命）；
// - 「立即发送」以服务端队列为准，不乐观出队或制造 pending。
const modulePath = path.join(WEB_ROOT, "src/app/useSessionQueueActions.ts");
const compiled = ts.transpileModule(rawReadFileSync(modulePath, "utf8"), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText;

function loadActions({ sendQueuedMessageNow }) {
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require: (id) => {
      if (id === "../services/dialog") return { alertDialog: () => {} };
      if (id === "../i18n") return { translateNow: (key) => key };
      if (id === "react") return { useCallback: (fn) => fn, useEffect: () => {}, useRef: (v) => ({ current: v }) };
      if (String(id).includes("sessionLock")) return { resolveLockedSessionKey: (v) => String(v || "") || undefined };
      if (String(id).endsWith("services/session")) return { sessionService: { sendQueuedMessageNow } };
      return {};
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: modulePath });
  return sandbox.exports.useSessionQueueActions;
}

function makeParams({ sessions = [], activeRoot = "proj", sendQueuedMessageNow = async () => true } = {}) {
  const sessionsRef = { current: sessions };
  const sessionWrites = createSessionWrites({
    read: () => sessionsRef.current,
    write: (next) => { sessionsRef.current = next; },
  });
  const params = {
    boundSessionByRootRef: { current: {} },
    bumpCacheVersion: () => { params.bumpCount += 1; },
    bumpCount: 0,
    currentRootIdRef: { current: activeRoot },
    drawerSessionByRootRef: { current: {} },
    interactionModeRef: { current: "main" },
    multiProjectPendingRef: { current: {} },
    optimisticDequeuedIdsRef: { current: {} },
    queuedMessagesBySessionRef: { current: {} },
    queueVersion: 0,
    rootSessionKey: (rootId, key) => `${rootId}::${key}`,
    scopedRootKey: (rootId) => rootId,
    selectedSessionRef: { current: null },
    sessionCacheRef: { current: {} },
    setDrawerSessionForRoot: () => {},
    setMultiProjectSessionPending: (rootId, key, pending) => {
      params.pendingWrites.push([rootId, key, pending]);
      params.multiProjectPendingRef.current[`${rootId}::${key}`] = pending;
    },
    pendingWrites: [],
    setQueueVersion: (next) => { params.queueVersion = typeof next === "function" ? next(params.queueVersion) : next; },
    sessionWrites,
  };
  const actions = loadActions({ sendQueuedMessageNow })(params);
  return { actions, params, sessionsRef };
}

test("pending: markSessionPending 幂等，且列表盖章不写 pending 字段", () => {
  const { actions, params, sessionsRef } = makeParams({
    sessions: [{ key: "s1", session_key: "s1", root_id: "proj", updated_at: "old" }],
  });
  params.sessionCacheRef.current["proj::s1"] = { key: "s1", updated_at: "old" };

  actions.markSessionPending("proj", "s1");
  const first = sessionsRef.current[0];
  const firstWrites = params.pendingWrites.length;
  const firstBumps = params.bumpCount;

  actions.markSessionPending("proj", "s1");
  const second = sessionsRef.current[0];

  assert.equal(firstWrites, 1, "首次必须写唯一真相表");
  assert.equal(params.pendingWrites.length, 1, "重复 pending 不能再写真相表");
  assert.equal(params.bumpCount, firstBumps, "重复 pending 不能再 bump cache 版本");
  assert.notEqual(first.updated_at, "old");
  assert.equal(second.updated_at, first.updated_at, "重复 pending 不刷新列表时间戳");
  assert.equal(first.pending, undefined, "列表项不得自带 pending 字段（唯一真相是 multiProjectPending）");
});

test("pending: 非当前根不盖章列表，只写真相表", () => {
  const { actions, params, sessionsRef } = makeParams({
    sessions: [{ key: "s1", session_key: "s1", root_id: "other", updated_at: "old" }],
    activeRoot: "proj",
  });
  actions.markSessionPending("other", "s1");
  assert.equal(sessionsRef.current[0].updated_at, "old", "切根后旧根的列表项不续命");
  assert.deepEqual(params.pendingWrites, [["other", "s1", true]]);
});

test("queue: 立即发送等待服务端对账，不制造 pending", async () => {
  let resolveSend;
  const { actions, params } = makeParams({ sendQueuedMessageNow: () => new Promise(resolve => { resolveSend = resolve; }) });
  const original = [{ id: "q1", content: "first" }, { id: "q2", content: "second" }];
  params.queuedMessagesBySessionRef.current["proj::s1"] = original;
  params.boundSessionByRootRef.current.proj = "s1";
  const sending = actions.handleSendQueuedMessageNow("q1");
  assert.deepEqual(params.queuedMessagesBySessionRef.current["proj::s1"], original);
  assert.deepEqual(params.pendingWrites, []);
  resolveSend(true);
  await sending;
  assert.deepEqual(params.queuedMessagesBySessionRef.current["proj::s1"], original);
});

test("queue: 立即发送失败时回滚队列并清除 optimistic 标记", async () => {
  const { actions, params } = makeParams({ sendQueuedMessageNow: async () => false });
  const cacheKey = "proj::s1";
  const original = [
    { id: "q1", content: "first" },
    { id: "q2", content: "second" },
  ];
  params.queuedMessagesBySessionRef.current[cacheKey] = original;
  params.boundSessionByRootRef.current["proj"] = "s1";

  await actions.handleSendQueuedMessageNow("q1");

  assert.deepEqual(params.queuedMessagesBySessionRef.current[cacheKey], original);
  assert.equal(params.optimisticDequeuedIdsRef.current[cacheKey]?.has("q1"), undefined);
  assert.deepEqual(params.pendingWrites, []);
});
