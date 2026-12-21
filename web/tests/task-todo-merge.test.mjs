// T4：统一待办/提醒入口。
//
// 后端会把同一条 Router 提问投影成两份派生字段（`pending_approval` 的
// question 与 `router_ask`）。卡片上只能出现一个入口；合并必须按稳定的
// 活动/目标 ID，不能按标题或正文相似度。不同活动（gate / router question /
// router alert）即使文案相同也必须各自保留；但问号类入口（worker ask 与
// router ask）在卡片上是同一个红色问号信号，同时命中时只留排在前面的那个。

import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskCardRows } from "../src/components/task/TaskCardRows.tsx";
import { dedupeTaskTodoEntries, taskTodoEntries } from "../src/components/task/taskTodoModel.ts";

const renderCard = (task) =>
  renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(TaskCardRows, {
        task: {
          id: "task-1",
          root_id: "root-1",
          task_template_id: "",
          task_template_name: "",
          status: "waiting_user",
          name: "登录接口",
          ...task,
        },
        sessionKeys: [],
        sessionByKey: {},
        getNodeColor: () => null,
        onOpenSession: () => {},
        onMove: () => {},
        onShowSessionError: () => {},
      }),
    ),
  );

test("同一 Router 提问的两种投影只产出一个入口，稳定 ID 用活动 ID", () => {
  const entries = taskTodoEntries({
    pending_approval: { kind: "question", activity_id: "act-7", title: "先做哪个？", node_name: "" },
    router_ask: { count: 2, since: "2026-12-10T01:00:00Z", question: "先做哪个？" },
  });
  const questions = entries.filter((entry) => entry.kind === "router_question");
  assert.equal(questions.length, 1, "question 与 router_ask 是同一目标的重复投影");
  assert.equal(questions[0].id, "activity:act-7", "身份取稳定活动 ID，不取标题");
  assert.equal(questions[0].count, 2, "合并后保留 Router ask 的聚合条数");
});

test("不同来源的入口按稳定 ID 各自保留，即使文案完全相同", () => {
  const entries = taskTodoEntries({
    pending_approval: { kind: "gate", activity_id: "gate-1", title: "同一段标题", node_name: "发布" },
    router_ask: { count: 1, since: "2026-12-10T02:00:00Z", question: "同一段标题" },
    router_alert: { kind: "turn_interrupted", count: 1, since: "2026-12-10T03:00:00Z" },
  });
  const ids = entries.map((entry) => entry.id);
  assert.equal(new Set(ids).size, ids.length, "入口 ID 必须互不相同");
  assert.deepEqual(
    entries.map((entry) => entry.kind),
    ["gate", "router_question", "router_alert"],
    "固定优先级排序，跨刷新稳定",
  );
});

test("worker ask 与 Router ask 同时存在时只留第一个问号", () => {
  const entries = taskTodoEntries({
    pending_asks: [
      { id: "ask-1", source: "session", kind: "question", created_at: "2026-12-10T00:00:00Z", questions: [{ question: "用哪个分支？" }] },
    ],
    router_ask: { count: 2, question: "走哪个？" },
  });
  assert.deepEqual(
    entries.map((entry) => entry.kind),
    ["worker_ask"],
    "两个问号合并成一个，保留排在前面的 worker ask",
  );
});

test("去重只认稳定 ID：同标题不同 ID 不合并，同 ID 才合并", () => {
  const sameTitle = "一段会让文本相似度算法误判的标题";
  const out = dedupeTaskTodoEntries([
    { id: "activity:a", kind: "gate", attention: true, nodeName: sameTitle },
    { id: "activity:a", kind: "gate", attention: true, nodeName: sameTitle },
    { id: "activity:b", kind: "gate", attention: true, nodeName: sameTitle },
  ]);
  assert.deepEqual(out.map((entry) => entry.id), ["activity:a", "activity:b"]);
});

test("重复投影在卡片上只渲染一个入口", () => {
  const html = renderCard({
    pending_approval: { kind: "question", activity_id: "act-7", title: "先做哪个？", node_name: "" },
    router_ask: { count: 1, since: "2026-12-10T01:00:00Z", question: "先做哪个？" },
  });
  const rendered = html.match(/data-badge-key="router_ask"/g) || [];
  assert.equal(rendered.length, 1, "同一 Router 提问只画一个徽章");
  assert.match(html, /data-todo-id="activity:act-7"/, "入口挂稳定活动 ID");
});

test("重复刷新（字段顺序变化）不改变入口顺序", () => {
  const base = {
    pending_approval: { kind: "gate", activity_id: "gate-9", title: "发布确认", node_name: "发布" },
    router_ask: { count: 1, since: "2026-12-10T01:00:00Z", question: "要不要继续？" },
  };
  const first = taskTodoEntries(base).map((entry) => entry.id);
  const second = taskTodoEntries({ ...base }).map((entry) => entry.id);
  assert.deepEqual(first, second);
});
test("persisted pending asks retain independent identities across updates", () => {
  const asks = [
    { id: "a", source: "router", kind: "question", questions: [{ question: "first?" }] },
    { id: "b", source: "router", kind: "question", questions: [{ question: "second?" }] },
    { id: "c", source: "action_gate", kind: "approval", action_summary: "review" },
  ];
  const entries = taskTodoEntries({ pending_asks: [...asks, asks[1]] });
  assert.deepEqual(entries.map(e => e.id), ["pending:a", "pending:b", "pending:c"]);
  assert.equal(entries[2].nodeName, "review");
  assert.deepEqual(taskTodoEntries({ pending_asks: asks.slice(1) }), entries.slice(1));
});

test("pending_asks 是待办真值：派生 pending_approval/router_ask 不重复画徽章", () => {
  const entries = taskTodoEntries({
    pending_asks: [
      { id: "q1", source: "router", kind: "question", created_at: "2026-12-10T01:00:00Z", questions: [{ question: "先做哪个？" }] },
      { id: "g1", source: "workflow_gate", kind: "approval", created_at: "2026-12-10T01:01:00Z", action_summary: "发布确认" },
    ],
    pending_approval: { kind: "question", activity_id: "q1", title: "先做哪个？", node_name: "" },
    router_ask: { count: 1, since: "2026-12-10T01:00:00Z", question: "先做哪个？" },
  });
  assert.deepEqual(entries.map((entry) => entry.id), ["pending:q1", "pending:g1"]);
  assert.deepEqual(entries.map((entry) => entry.kind), ["router_question", "gate"]);
  const html = renderCard({
    pending_asks: [
      { id: "q1", source: "router", kind: "question", created_at: "2026-12-10T01:00:00Z", questions: [{ question: "先做哪个？" }] },
      { id: "g1", source: "workflow_gate", kind: "approval", created_at: "2026-12-10T01:01:00Z", action_summary: "发布确认" },
    ],
    pending_approval: { kind: "gate", activity_id: "g1", title: "发布确认", node_name: "发布" },
    router_ask: { count: 1, since: "2026-12-10T01:00:00Z", question: "先做哪个？" },
  });
  assert.equal((html.match(/data-badge-key="router_ask"/g) || []).length, 1);
  assert.equal((html.match(/data-badge-key="human_gate"/g) || []).length, 1);
});
