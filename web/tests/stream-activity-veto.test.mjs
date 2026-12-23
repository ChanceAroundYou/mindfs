import * as revisions from "../src/shared/sessionRevision";
import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";
import { createSessionWrites } from "./sessionWritesHarness.mjs";

// B：流活动否决。
//
// 问题：pc/wsl 远端会话在跑自主循环时，服务端 pending 表只在「有边界回合」时登记，
// 回合边界后的后台流事件会以空 RootID 惰性建条目 —— `ListReplyingSessions` 跳过它，
// 5s 轮询每轮都把这个键判成「刚完成」→ 重锚 → ready → 重放，状态条 5 秒一跳。
//
// 止血：客户端记录每个 pending 键最近一次收到**活事件**的时间；TTL 内即使轮询
// 说「不在回复中」也不清 pending，安静超过 TTL 才照常收尾。重放快照（`_replay`）
// 不刷新时钟，否则 5 秒重放自己就能把灯永久点亮。

function transpile(relativePath) {
  const source = readFileSync(new URL(`../${relativePath}`, import.meta.url), "utf8");
  return ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
}

function loadSandbox(relativePath, requireStub = () => ({}), extra = {}) {
  const sandbox = { exports: {}, module: { exports: {} }, require: requireStub, ...extra };
  vm.runInNewContext(transpile(relativePath), sandbox, { filename: relativePath });
  return sandbox.exports;
}

function loadActivity() {
  return loadSandbox("src/shared/streamActivity.ts");
}

function loadPendingCompletion() {
  return loadSandbox("src/shared/pendingCompletion.ts", (id) => {
    if (id.includes("scope")) {
      return { parseSessionScopeKey: () => ({}), sessionKeyNodeId: () => "" };
    }
    return {};
  });
}

function loadStreamHandler(activity) {
  return loadSandbox(
    "src/app/realtimeWsSessionStream.ts",
    (id) => {
      if (id.includes("sessionListMerge")) return { mergeSessionItems: (items) => items };
      if (id.includes("sessionDuration")) {
        return { streamEventTimestamp: (event, fallback) => event.timestamp || fallback };
      }
      if (id.includes("net/error")) return { reportError: () => {} };
      if (id.includes("sessionRevision")) return revisions;
      if (id.includes("streamActivity")) return activity;
      return {};
    },
    { setTimeout, clearTimeout },
  );
}

test("流活动时钟：TTL 内算活跃，过期后不活跃", () => {
  const { STREAM_ACTIVITY_TTL_MS, noteStreamActivity, streamActiveRecently, pruneStreamActivity, resetStreamActivityForTests } =
    loadActivity();
  assert.equal(STREAM_ACTIVITY_TTL_MS, 15_000);

  resetStreamActivityForTests();

  assert.equal(streamActiveRecently("home::r::s", 1_000), false, "没记过事件的键不活跃");
  noteStreamActivity("", 1_000); // 空键是 no-op
  assert.equal(streamActiveRecently("", 1_000), false);

  noteStreamActivity("home::r::s", 1_000);
  assert.equal(streamActiveRecently("home::r::s", 1_000), true);
  assert.equal(streamActiveRecently("home::r::s", 1_000 + 14_999), true);
  assert.equal(
    streamActiveRecently("home::r::s", 1_000 + 15_000),
    false,
    "TTL 一到就必须放行，否则完成音/未读/重锚永远不会发生",
  );

  // prune 只清过期键，新鲜键保留（表不会随会话数量无界增长）。
  resetStreamActivityForTests();
  noteStreamActivity("stale", 0);
  noteStreamActivity("fresh", 16_000);
  pruneStreamActivity(16_000);
  assert.equal(streamActiveRecently("stale", 16_000), false);
  assert.equal(streamActiveRecently("fresh", 16_000), true);

  resetStreamActivityForTests();
  assert.equal(streamActiveRecently("fresh", 16_000), false, "reset 清空模块级状态（测试隔离）");
});

test("pending 合并：活跃键保持点亮，静默键照常清除", () => {
  const { retainRecentlyActivePending } = loadPendingCompletion();

  // 轮询说两条都「不在回复中」，但只有 a 还在出活事件。
  const previous = { "home::r::a": true, "home::r::b": true };
  const next = {};
  const active = new Set(["home::r::a"]);
  const out = retainRecentlyActivePending(previous, next, (key) => active.has(key));
  assert.equal(out["home::r::a"], true, "TTL 内有活事件的键不能被清成完成");
  assert.equal(out["home::r::b"], undefined, "安静超过 TTL 的键要按轮询结果清除");
  assert.deepEqual(next, {}, "不能就地修改轮询合并结果");

  // 已有的新键不受影响；清掉的键不能靠「上一轮是 true」复活别的键。
  const out2 = retainRecentlyActivePending(
    { "home::r::a": true },
    { "pc::r::x": true },
    (key) => key === "home::r::a",
  );
  assert.deepEqual(JSON.parse(JSON.stringify(out2)), { "pc::r::x": true, "home::r::a": true });

  // 上一轮本来就不在 pending：活跃事件不能凭空点亮（仍需 markSessionPending）。
  const out3 = retainRecentlyActivePending({}, { "pc::r::x": true }, () => true);
  assert.deepEqual(JSON.parse(JSON.stringify(out3)), { "pc::r::x": true });

  // 轮询明确给了 false（出现在 list 里但未 active）：活跃期也按 true 保住，
  // 这与「缺席该节点」不同 —— 两种情况都不该在流还活着时收尾。
  const out4 = retainRecentlyActivePending({ "home::r::a": true }, { "home::r::a": false }, () => true);
  assert.equal(out4["home::r::a"], true);

  // 没有需要保留的键时返回原对象（调用方据此避免多余渲染/重算）。
  const same = { "pc::r::x": true };
  assert.equal(retainRecentlyActivePending({ "home::r::a": true }, same, () => false), same);
});

test("流 handler：活事件刷新活动时钟，重放快照与终止事件不刷新", () => {
  const calls = { activity: [], mark: [] };
  const activity = {
    noteStreamActivity: (key, now) => calls.activity.push([key, now]),
  };
  const { createRealtimeWsSessionStreamHandler } = loadStreamHandler(activity);
  const ref = (current) => ({ current });
  const ctx = {
    refs: {
      currentRootIdRef: ref("root"),
      currentRootNodeIdRef: ref("home"),
      pendingBySessionRef: ref({}),
      sessionCacheRef: ref({}),
    },
    setters: {
      setCodexRateLimitsRefreshToken: (update) => update(0),
      setMultiProjectSessionGroups: (update) => update([]),
sessionWrites: createSessionWrites({ read: () => [], write: () => {} }),
    },
    actions: {
      appendAgentChunkForSession: () => {},
      appendCompactNoticeForSession: () => {},
      appendPlanUpdateForSession: () => {},
      appendThoughtChunkForSession: () => {},
      appendTodoUpdateForSession: () => {},
      appendToolCallForSession: () => {},
      attachContextWindowToLatestAssistant: () => {},
      bumpCacheVersion: () => {},
      getNodeIdForRoot: () => "home",
      markSessionPending: (...args) => calls.mark.push(args),
      playNotificationSound: () => {},
      resolveRootForSessionKey: () => null,
    },
    values: {
      rootSessionKey: (root, key) => `home::${root}::${key}`,
      t: (key) => key,
    },
  };
  const handler = createRealtimeWsSessionStreamHandler(ctx, {
    handleSessionStreamDone: () => {},
  });
  const live = (type) => ({
    root_id: "root",
    session_key: "s1",
    _nodeId: "home",
    event: { type, timestamp: new Date().toISOString() },
  });

  // reset 快照：不刷新时钟（否则每次 5s 重放都会把 TTL 续上，僵尸流永久点亮）。
  handler({ ...live("tool_call_update"), _replay: true });
  assert.deepEqual(calls.activity, [], "重放快照不能刷新活动时钟");

  handler(live("tool_call_update"));
  assert.equal(calls.activity.length, 1, "活事件必须刷新活动时钟");
  assert.equal(calls.activity[0][0], "home::root::s1", "键口径必须与 pending 表一致");
  assert.deepEqual(calls.mark, [["root", "s1"]]);

  // 终止事件是「这一轮结束」的信号：不刷新时钟，让完成判定按时发生。
  handler(live("message_done"));
  handler(live("error"));
  assert.equal(calls.activity.length, 1, "message_done / error 不刷新活动时钟");
});

test("轮询 hook：活动否决夹在节点合并与完成差分之间", () => {
  const source = readFileSync(
    new URL("../src/app/useReplyingSessionPoll.ts", import.meta.url),
    "utf8",
  );
  assert.match(source, /pruneStreamActivity\(\s*now\s*\)/);
  assert.match(
    source,
    /retainRecentlyActivePending\(\s*previousPending,\s*mergeReplyingStateByNode\([^)]*\),\s*\(key\)\s*=>\s*streamActiveRecently\(key,\s*now\)/,
    "否决必须作用在按节点合并之后、完成差分之前",
  );
  const pruneAt = source.indexOf("pruneStreamActivity(now)");
  const retainAt = source.indexOf("retainRecentlyActivePending(");
  const diffAt = source.indexOf("newlyCompletedPendingKeys(");
  assert.ok(pruneAt >= 0 && retainAt > pruneAt && diffAt > retainAt,
    "顺序：prune → retain → 完成差分；差分必须读到否决后的 nextPending");
});