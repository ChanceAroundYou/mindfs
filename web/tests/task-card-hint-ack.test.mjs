import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test, vi } from "vitest";

// 任务卡「打开即已读」（Scope: G-YW）：
//   1) 行为层：ackTaskCard/filterUnseenTodoEntries/isResultAcked 真的按稳定 id/文本
//      记账，并且能把已读提示藏起来、把换新 id 的提示留下。
//   2) 集成层：TaskCardRows 的每一处提示都以 ack 为门；两条开卡路径都调 ackTaskCard。
// 行为层用真实 localStorage mock + 每次重载模块拿干净账本，避免模块级 cache 串测试。

function installLocalStorage() {
  const store = new Map();
  globalThis.localStorage = {
    getItem: (key) => (store.has(key) ? store.get(key) : null),
    setItem: (key, value) => {
      store.set(key, String(value));
    },
    removeItem: (key) => {
      store.delete(key);
    },
    clear: () => store.clear(),
  };
  return store;
}

async function loadModule() {
  vi.resetModules();
  return await import(new URL("../src/components/task/taskCardAck.ts", import.meta.url).href);
}

async function loadTodoModel() {
  return await import(new URL("../src/components/task/taskTodoModel.ts", import.meta.url).href);
}

function makeTask(overrides = {}) {
  return {
    id: "t1",
    aux_flags: { ask_user_waiting: true },
    latest_attention: { body: "注意", severity: "info", createdAt: "2026-01-01T00:00:00Z" },
    result_summary: "done",
    ...overrides,
  };
}

test("ackTaskCard 记录稳定 todo id、结果文本与正文标记", async () => {
  installLocalStorage();
  const { ackTaskCard, getTaskCardAck } = await loadModule();
  const { taskTodoEntries } = await loadTodoModel();
  const task = makeTask();
  ackTaskCard(task);
  const ack = getTaskCardAck("t1");
  assert.ok(ack, "账本应记录这张卡");
  const expected = taskTodoEntries(task)
    .map((entry) => entry.id)
    .sort();
  assert.deepEqual([...ack.seenTodoIds].sort(), expected, "看到的提示身份全部入账");
  assert.equal(ack.result, "done");
  assert.equal(ack.body, true);
});

test("filterUnseenTodoEntries 藏掉看过的 id，留下换新 id 的提示", async () => {
  installLocalStorage();
  const { ackTaskCard, getTaskCardAck, filterUnseenTodoEntries } = await loadModule();
  ackTaskCard(makeTask());
  const ack = getTaskCardAck("t1");
  const entries = [
    { id: "worker_ask", kind: "worker_ask" },
    { id: "activity:new", kind: "attention" },
  ];
  const visible = filterUnseenTodoEntries(entries, ack).map((entry) => entry.id);
  assert.deepEqual(visible, ["activity:new"], "看过的藏起来，新提示仍显示");
});

test("isResultAcked 只在结果文本未变时为真", async () => {
  installLocalStorage();
  const { ackTaskCard, getTaskCardAck, isResultAcked } = await loadModule();
  ackTaskCard(makeTask());
  const ack = getTaskCardAck("t1");
  assert.equal(isResultAcked(ack, "done"), true, "文本未变 → 隐藏");
  assert.equal(isResultAcked(ack, "新一轮结果"), false, "结果更新 → 重新显示");
  assert.equal(isResultAcked(undefined, "done"), false, "从没打开过 → 显示");
});

test("再次打开把新出现的提示并进已读集合（并集，不覆盖）", async () => {
  installLocalStorage();
  const { ackTaskCard, getTaskCardAck } = await loadModule();
  ackTaskCard(makeTask());
  ackTaskCard(
    makeTask({
      aux_flags: { ask_user_waiting: false },
      latest_attention: { body: "第二次", severity: "warning", createdAt: "2026-01-02T00:00:00Z" },
      result_summary: "done",
    }),
  );
  const ack = getTaskCardAck("t1");
  assert.ok(ack.seenTodoIds.includes("worker_ask"), "上一次已读的 worker_ask 不被这次覆盖掉");
  assert.ok(ack.seenTodoIds.length >= 2, "两次打开过的提示都在账上");
});

test("账本跨模块重载存活（等同刷新页面）", async () => {
  installLocalStorage();
  const first = await loadModule();
  first.ackTaskCard(makeTask());
  const second = await loadModule();
  assert.ok(second.getTaskCardAck("t1"), "刷新后仍记得已读");
});

test("TaskCardRows 的每一处提示都以 ack 为门", () => {
  const src = readFileSync(new URL("../src/components/TaskCardRows.tsx", import.meta.url), "utf8");
  assert.match(src, /useTaskCardAck\(/, "订阅已读账本");
  assert.match(
    src,
    /filterUnseenTodoEntries\(taskTodoEntries\(task\),\s*cardAck\)/,
    "待办/提醒徽标按已读过滤",
  );
  assert.match(src, /archived \|\| cardAck\?\.body \? null : children/, "正文预览以 ack.body 为门");
  assert.match(src, /resultSummary && !resultAcked \?/, "结果摘要以 ack 为门");
});

test("两条开卡路径都把当前提示记为已读", () => {
  const drawer = readFileSync(new URL("../src/app/useAppTaskDrawer.ts", import.meta.url), "utf8");
  const composition = readFileSync(new URL("../src/app/useAppViewComposition.ts", import.meta.url), "utf8");
  assert.match(drawer, /ackTaskCard\(task\)/, "项目看板开卡记为已读");
  assert.match(composition, /ackTaskCard\(item\.task\)/, "工作台开卡记为已读");
});