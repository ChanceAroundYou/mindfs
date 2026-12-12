import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";
import {
  ROOT,
  makeStorage,
  loadUnread,
  makeWindowStub,
} from "./notificationSoundHarness.mjs";

// 提示音与「完成未读」（G-KA）。
//
// 用户 2026-10-25 的诉求有三条，这里逐条钉住：
//   ① 三类事件（完成 / 需要介入 / 出错）各有明确可辨的提示音；
//   ② 提示音有专门设置入口（总开关 + 音量 + 逐事件开关）；
//   ③ 任务完成除了灭灯，还要留一个「完成未读」徽标，只有被查看才消失。
//
// 未读键必须是 `nodeId::rootId::sessionKey`：只按 sessionKey 存时，同名项目/同名 key
// 跨节点会互相点亮（这正是前几轮「未读一直不实现」的两个根因之一 —— 另一个是
// 多项目列表压根没读这份状态）。
// ── 未读存储 ───────────────────────────────────────────────────────

test("未读键带节点与项目，跨节点同名会话不互相点亮", () => {
  const localStorage = makeStorage();
  const ui = loadUnread(localStorage, makeWindowStub());
  assert.equal(ui.unreadKey("pc", "proj", "s1"), "pc::proj::s1");
  assert.equal(
    ui.unreadKey("fn", "proj", "s1") === ui.unreadKey("pc", "proj", "s1"),
    false,
    "不同节点的同名会话键必须不同",
  );
  // 会话项取键三者取齐；缺 key 时不产生键（否则所有空 key 会话共用一个未读位）
  assert.equal(
    ui.unreadKeyOfSession({ _nodeId: "pc", root_id: "proj", key: "s1" }),
    "pc::proj::s1",
  );
  assert.equal(
    ui.unreadKeyOfSession({ key: "s1" }, "fallback"),
    "::fallback::s1",
    "缺 _nodeId 时用空节点段占位，避免与带节点的键串味",
  );
});

test("未读增删会持久化并通知订阅者", () => {
  const localStorage = makeStorage();
  const windowStub = makeWindowStub();
  const ui = loadUnread(localStorage, windowStub);
  const seen = [];
  const off = ui.unreadCompletedSubscribe((set) => seen.push([...set]));

  ui.unreadCompletedAdd("pc::proj::s1");
  assert.deepEqual([...seen.at(-1)], ["pc::proj::s1"], "订阅者必须立刻收到新增");
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    ["pc::proj::s1"],
    "状态落在前端 localStorage（v3 是 key→时间戳，供 6 小时过期）",
  );

  ui.unreadCompletedRemove("pc::proj::s1");
  assert.deepEqual([...seen.at(-1)], [], "点开即灭");

  // 另一个标签页改了 → storage 事件是唯一的跨标签页同步信号
  localStorage.setItem("mindfs.unreadCompleted.v3", JSON.stringify({ "fn::proj::s9": Date.now() }));
  windowStub.emit("storage", { key: "mindfs.unreadCompleted.v3" });
  assert.deepEqual([...seen.at(-1)], ["fn::proj::s9"]);

  off();
  const before = seen.length;
  ui.unreadCompletedAdd("pc::proj::s2");
  assert.equal(seen.length, before, "退订后不再回调");
  assert.equal(windowStub.listeners.get("storage")?.size ?? 0, 0, "退订必须摘掉 storage 监听");
});

test("v1 未读键（只按 sessionKey）直接丢弃，不做迁移", () => {
  const localStorage = makeStorage();
  localStorage.setItem("mindfs.unreadCompleted", JSON.stringify(["s1", "s2"]));
  loadUnread(localStorage, makeWindowStub());
  assert.equal(
    localStorage.getItem("mindfs.unreadCompleted"),
    null,
    "v1 无从推断节点/项目，迁移等于把误标带过来",
  );
});

test("v2 无时间戳数组迁移到 v3，并按迁移时刻起算过期", () => {
  const localStorage = makeStorage();
  localStorage.setItem("mindfs.unreadCompleted.v2", JSON.stringify(["pc::proj::s1", "fn::proj::s2"]));
  const ui = loadUnread(localStorage, makeWindowStub());
  const stored = JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"));
  assert.deepEqual(Object.keys(stored), ["pc::proj::s1", "fn::proj::s2"]);
  assert.ok(Object.values(stored).every((at) => typeof at === "number" && at > 0));
  assert.equal(localStorage.getItem("mindfs.unreadCompleted.v2"), null, "迁移后清掉旧键");
  const seen = [];
  ui.unreadCompletedSubscribe((s) => seen.push([...s]));
  assert.deepEqual(seen.at(-1), ["pc::proj::s1", "fn::proj::s2"], "迁移项立即可见");
});

test("完成提示超过 6 小时自动消失", () => {
  const localStorage = makeStorage();
  const ui = loadUnread(localStorage, makeWindowStub());
  const now = Date.now();
  ui.unreadCompletedAdd("pc::proj::stale", now - 7 * 60 * 60 * 1000);
  ui.unreadCompletedAdd("pc::proj::fresh", now - 60 * 1000);
  const seen = [];
  ui.unreadCompletedSubscribe((s) => seen.push([...s]));
  assert.deepEqual(seen.at(-1), ["pc::proj::fresh"], "超过 6 小时的提示必须消失");

  ui.unreadCompletedPrune(now);
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    ["pc::proj::fresh"],
    "修剪必须写回存储，刷新后也不会复活",
  );
});

test("已读回执只撤它之前那次完成，不吞同会话的新完成", () => {
  const localStorage = makeStorage();
  const ui = loadUnread(localStorage, makeWindowStub());
  const readAt = Date.now();
  ui.unreadCompletedAdd("pc::proj::old", readAt - 1000);
  ui.unreadCompletedAdd("pc::proj::new", readAt + 1000);

  ui.unreadCompletedRemoveBefore("pc::proj::old", readAt);
  ui.unreadCompletedRemoveBefore("pc::proj::new", readAt);
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    ["pc::proj::new"],
    "回执时刻之前那次完成撤掉，之后那次保留",
  );

  ui.unreadCompletedRemoveBefore("pc::proj::new", Number.NaN);
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    [],
    "回执时间不可解析时退回无条件删除，避免幽灵徽标",
  );
});

// ── 选中即已读 ─────────────────────────────────────────────────────

test("清未读挂在选择漏斗上，覆盖列表点击/深链/看板跳转", () => {
  const source = fs.readFileSync(path.resolve(ROOT, "src/app/useSessionSelection.ts"), "utf8");
  const removeAt = source.indexOf("unreadCompletedRemove(");
  const bindAt = source.indexOf("setBoundSessionForRoot(targetRoot, key)");
  assert.ok(removeAt > 0, "handleSelectSession 必须清未读");
  assert.ok(
    removeAt < bindAt,
    "清除要发生在绑定之前 —— 绑定后列表已重渲染，会先闪一下红点",
  );
  assert.match(
    source,
    /unreadCompletedRemove\(unreadKey\(nextNode, targetRoot, key\)\)/,
    "键必须用 handleSelectSession 算出的同一个 nextNode/targetRoot/key",
  );
});
