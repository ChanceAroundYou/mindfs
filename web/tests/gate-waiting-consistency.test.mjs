import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ConversationMessages } from "../src/components/task/ConversationView.tsx";
import { visibleConversationActivities } from "../src/shared/activityModel.ts";

// #88 现场形状：整轮跑完、末端 gate 等待审批。当时同屏出现两张冲突的卡 ——
// 占位回复「验收 / 等待你处理」和审批卡并存，用户分不清哪个才是要处理的对象。
// 这里按真实数据形状钉住修复：等待审批时只留审批卡，占位回复不冒充结果。

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");

const base = {
  task_id: "task_88",
  author: "agent",
  workflow_choice: "empty",
  created_at: "2026-11-19T08:14:23Z",
};

// task_activities 真实行：占位回复由结算写成 waiting_user + summary=gate prompt。
const userMessage = {
  ...base,
  id: "act_6845c9b3",
  type: "user_message",
  author: "user",
  role: "user",
  body: "目标：把「worktree 收尾」完整做成 MindFS 原生能力",
};

const placeholderReply = {
  ...base,
  id: "act_bc785bf0",
  type: "agent_reply",
  role: "agent",
  body: "",
  status: "waiting_user",
  summary: "验收",
  purpose: "reply",
  runflow_id: "run-d3ef85eed889c18f",
  reply_to_id: "act_6845c9b3",
};

const waitingGate = {
  ...base,
  id: "wf:run-d3ef85eed889c18f:verify::0:1:human_waiting",
  type: "human_gate",
  author: "system",
  role: "system",
  body: "等待你确认：验收",
  status: "waiting_user",
  runflow_id: "run-d3ef85eed889c18f",
  node_id: "run-d3ef85eed889c18f:verify::0:1",
  payload_json: JSON.stringify({
    prompt: "验收",
    graph_node_id: "verify",
    node_name: "验收",
    node_id: "run-d3ef85eed889c18f:verify::0:1",
    upstream: [{ graph_node_id: "implement", name: "代码实现", summary: "已补齐 B4 并跑完门禁。" }],
  }),
};

const progressReport = {
  ...base,
  id: "act_01bc6274",
  type: "agent_reply",
  role: "agent",
  body: "已用「新功能开发」流程开始。",
  status: "completed",
  purpose: "progress",
  reply_to_id: "act_6845c9b3",
};

const render = (activities) =>
  renderToString(
    React.createElement(
      I18nProvider,
      null,
      React.createElement(ConversationMessages, { activities }),
    ),
  );

// S9 起审批控件不在对话流里：对话流只留可读的系统行，回答入口是任务详情顶部的
// pending_asks 卡（见 task-pending-ask.test.mjs）。这里钉的是「占位回复被抑制、
// 对话流不冒充审批控件」这一半。
test("#88 形状：等待审批时占位回复不显示，对话流只留系统行", () => {
  const visible = visibleConversationActivities([userMessage, placeholderReply, waitingGate, progressReport]);
  assert.deepEqual(
    visible.map((a) => a.id),
    [userMessage.id, waitingGate.id, progressReport.id],
    "the waiting placeholder reply is suppressed, everything else survives",
  );
  const html = render(visible);
  assert.doesNotMatch(html, /data-testid="task-human-gate"/, "审批卡已退役");
  assert.doesNotMatch(html, /task-pending-ask-approve/, "对话流不画批准/驳回");
  assert.doesNotMatch(html, /Waiting for you/, "no leftover 等待你处理 chip");
});

test("等待中的 gate 行在对话流里是可读系统消息，不带审批按钮", () => {
  const html = render([userMessage, waitingGate]);
  assert.match(html, /等待你确认：验收/, "prompt 仍可读");
  assert.doesNotMatch(html, /data-testid="task-pending-ask-approve"/);
});

test("没有 gate 时等待中的占位回复照常显示", () => {
  // condition 求值失败等场景同样停 waiting_user，但没有审批卡可看：那行是唯一说明。
  const visible = visibleConversationActivities([userMessage, placeholderReply]);
  assert.deepEqual(visible.map((a) => a.id), [userMessage.id, placeholderReply.id]);
});

test("gate 结算后占位回复回到结果行", () => {
  const settledGate = {
    ...waitingGate,
    status: "completed",
    payload_json: JSON.stringify({ ...JSON.parse(waitingGate.payload_json), decision: "approve", status: "success" }),
  };
  const settledReply = { ...placeholderReply, status: "completed", summary: "验收通过，已收尾。" };
  const visible = visibleConversationActivities([userMessage, settledReply, settledGate]);
  assert.deepEqual(visible.map((a) => a.id), [userMessage.id, settledReply.id, settledGate.id]);
});

test("只抑制同一 Run 的占位行，别的 Run 不受影响", () => {
  const otherReply = { ...placeholderReply, id: "other", runflow_id: "run-other" };
  const visible = visibleConversationActivities([waitingGate, otherReply]);
  assert.deepEqual(visible.map((a) => a.id), [waitingGate.id, otherReply.id]);
});

test("ConversationMessages 过滤走同一个函数，不是另写一套", () => {
  const view = read("../src/components/task/ConversationView.tsx");
  // S3 起对话流统一走 splitConversationActivities；它内部仍先调用
  // visibleConversationActivities 做 gate 占位过滤，不另写一套判据。
  assert.match(view, /splitConversationActivities\(activities\)/);
  const model = read("../src/shared/activityModel.ts");
  assert.match(model, /visibleConversationActivities\(activities\)/);
});
