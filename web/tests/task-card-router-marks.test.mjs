import assert from "node:assert/strict";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { TaskCardRows } from "../src/components/task/TaskCardRows.tsx";
import { taskRouterAskBadge } from "../src/components/task/routerAskModel.ts";

// 任务卡上的两类 Router 来源标记：
//   1. router_ask —— Router 自己派发的提问（session_key 为空的 waiting_user 卡）；
//      会话 worker 透传的 ask 走统一待办 pending_asks（source=session），两者来源分得开。
//      两者同时存在时只画第一个问号（worker ask），不在同一张卡上并排两个问号。
//   2. latest_attention —— 最新一条提醒保留 severity，与错误和报警共用感叹号。
//
// worker ask 的真值源是 pending_asks（G-WTQ 前的 aux_flags.ask_user_waiting 已退役），
// 所以这里的「worker ask」输入一律用 pending_asks 里的 session/question 项。

const baseTask = {
  id: "task-1",
  root_id: "root-1",
  status: "waiting_user",
  created_at: "2026-11-25T10:00:00Z",
  updated_at: "2026-11-25T10:00:00Z",
};

const cardHtml = (task) =>
  renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(TaskCardRows, {
        task,
        sessionKeys: [],
        sessionByKey: {},
        getNodeColor: () => null,
        onOpenSession: () => {},
        onMove: () => {},
        onShowSessionError: () => {},
      }),
    ),
  );

test("router_ask 纯函数：缺失不产生角标，count 归一到 >=1，问题正文去空白", () => {
  assert.equal(taskRouterAskBadge(null), null);
  assert.equal(taskRouterAskBadge(undefined), null);
  assert.equal(taskRouterAskBadge({}), null);
  assert.equal(taskRouterAskBadge({ router_ask: undefined }), null);

  const badge = taskRouterAskBadge({
    router_ask: { count: 0, since: "2026-11-25T09:00:00Z", question: "  走哪个？ " },
  });
  assert.equal(badge.key, "router_ask");
  assert.equal(badge.count, 1);
  assert.equal(badge.question, "走哪个？");
  assert.equal(badge.since, "2026-11-25T09:00:00Z");
  assert.equal(badge.attention, true);
});

test("Router ask 与 worker ask 的徽标 key/文案/图标互不混用", () => {
  const workerLabel = translateNow("task.waitingUser");
  const routerLabel = translateNow("task.routerAskWaitingTitle", { question: "走哪个？" });
  const workerAsk = {
    id: "ask-1",
    source: "session",
    kind: "question",
    created_at: "2026-11-25T09:30:00Z",
    questions: [{ question: "用哪个分支？" }],
  };

  // 只有 worker ask：不能出现 Router 的文案或圆圈图标。
  const workerOnly = cardHtml({
    ...baseTask,
    pending_asks: [workerAsk],
  });
  assert.ok(workerOnly.includes(workerLabel), "worker ask 用 task.waitingUser");
  assert.ok(!workerOnly.includes(routerLabel), "worker ask 不得冒充 Router ask");
  assert.ok(!workerOnly.includes('stroke="#ef4444"'), "worker ask 不得画成 Router 图标");

  // 只有 Router ask：不能出现 worker 的问号文案；图标统一用告警红。
  const routerOnly = cardHtml({
    ...baseTask,
    router_ask: { count: 1, question: "走哪个？" },
  });
  assert.ok(routerOnly.includes(routerLabel), "Router ask 带上问题正文");
  assert.ok(routerOnly.includes('stroke="#ef4444"'), "Router ask 图标与会话 ask 同为红色");
  assert.ok(!routerOnly.includes(workerLabel), "Router ask 不得复用 worker 文案");

  // 两者同时存在：只画第一个问号（worker ask），Router ask 不再重复，
  // 卡片上不会并排两个红色问号。
  const both = cardHtml({
    ...baseTask,
    pending_asks: [workerAsk],
    router_ask: { count: 2, question: "走哪个？" },
  });
  assert.ok(both.includes(workerLabel), "保留第一个问号：worker ask");
  assert.ok(!both.includes(routerLabel), "Router ask 问号不再重复出现");
  assert.ok(!both.includes('stroke="#ef4444"'), "不画第二个（Router）问号图标");
});

test("提醒、错误和 Router 报警共用一个橙黄感叹号，保留详情、严重度和已读语义", () => {
  const html = cardHtml({ ...baseTask, last_error: "会话失败",
    router_alert: { kind: "turn_stalled", count: 2 },
    latest_attention: { body: "复核不可用", severity: "warning" } });
  assert.equal((html.match(/data-testid="task-card-attention"/g) || []).length, 1);
  assert.match(html, /data-severity="warning"/);
  assert.match(html, /title="[^"]*会话失败[^"]*复核不可用[^"]*"/);
  assert.doesNotMatch(html, />复核不可用</);
  assert.match(html, /color:var\(--status-warn\)/);
  for (const [severity, expected] of [["error", "error"], ["unknown", "info"]]) {
    const markup = cardHtml({...baseTask, latest_attention:{body:"提醒", severity}});
    assert.ok(markup.includes('data-severity="' + expected + '"'));
  }
  assert.doesNotMatch(cardHtml(baseTask), /data-testid="task-card-attention"/);
});
