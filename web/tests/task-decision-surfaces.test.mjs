// T4：统一待办入口不得吞并三类决策的独立语义。
//
// - Router question 仍走 TaskQuestionCard / AskUserQuestionCard 的答题路径；
// - workflow human_gate 的批准/驳回走任务详情的统一 pending_asks 卡（S9 起
//   TaskHumanGateCard 退役，对话流只留可读系统行）；
// - 受保护动作 approval 仍走会话里的 ActionApprovalCard 审批路径。
//
// 卡片待办徽章只是投影，不接管这些动作绑定，也不替代服务端校验。

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ActivityMessage } from "../src/components/task/ActivityMessage.tsx";

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");

const renderActivity = (activity) =>
  renderToString(React.createElement(I18nProvider, null, React.createElement(ActivityMessage, { activity })));

test("question 活动仍渲染答题卡，并绑定原回答回调", () => {
  const html = renderActivity({
    id: "q1",
    task_id: "t1",
    type: "question",
    role: "agent",
    workflow_choice: "empty",
    status: "waiting_user",
    created_at: "2026-12-10T01:00:00Z",
    session_key: "",
    tool_use_id: "",
    body: "先做哪个？",
    payload_json: JSON.stringify({
      source: "router",
      questions: [{ question: "先做哪个？", header: "拍板", options: [{ label: "A" }, { label: "B" }] }],
    }),
  });
  assert.match(html, /data-testid="ask-user-state"/, "仍是提问卡，不是普通待办");
  const message = read("../src/components/task/ActivityMessage.tsx");
  assert.match(message, /activity\.type === "question"[\s\S]*?<TaskQuestionCard/, "question 分派到 TaskQuestionCard");
  const question = read("../src/components/task/TaskQuestionCard.tsx");
  assert.match(question, /<AskUserQuestionCard/, "沿用 AskUserQuestionCard 的提交路径");
  assert.match(question, /onAnswer/, "回答回调未被替换");
});

test("human_gate 活动不再在对话流里画审批卡", () => {
  const html = renderActivity({
    id: "g1",
    task_id: "t1",
    type: "human_gate",
    role: "system",
    status: "waiting_user",
    created_at: "2026-12-10T02:00:00Z",
    body: "确认可以上线",
    payload_json: JSON.stringify({
      prompt: "确认可以上线",
      graph_node_id: "verify",
      node_name: "验收",
      node_id: "run-1:verify::0:1",
    }),
  });
  assert.match(html, /确认可以上线/, "审批问题在对话流里仍可读");
  assert.doesNotMatch(html, /data-testid="task-human-gate"/, "审批卡已退役");
  const message = read("../src/components/task/ActivityMessage.tsx");
  assert.doesNotMatch(message, /TaskHumanGateCard|onGateDecision/, "对话流不含审批分支");
  // 入口搬到任务详情的统一 Ask 卡，动作词表与旧卡一致。
  const card = read("../src/components/task/TaskPendingAskCard.tsx");
  assert.match(card, /data-testid="task-pending-ask-approve"/);
  assert.match(card, /data-testid="task-pending-ask-reject"/);
  assert.doesNotMatch(card, /postTaskComment\(/, "审批不走普通留言端点");
  const service = read("../src/services/task/pendingAsk.ts");
  assert.match(service, /pending-asks/, "审批回答走统一 pending-asks 端点");
});

test("受保护动作 approval 仍由会话 ActionApprovalCard 承接", () => {
  const card = read("../src/components/session/ActionApprovalCard.tsx");
  assert.match(card, /onDecide\("approve"\)/, "approve 绑定原回调");
  assert.match(card, /onDecide\("reject"\)/, "reject 绑定原回调");
  const timeline = read("../src/components/session/SessionViewerTimeline.tsx");
  assert.match(timeline, /<ActionApprovalCard/, "会话时间线仍渲染审批卡");
});

test("待办模型/卡片徽章不接管三类决策组件", () => {
  const model = read("../src/components/task/taskTodoModel.ts");
  assert.doesNotMatch(model, /TaskQuestionCard|TaskPendingAskCard|ActionApprovalCard/);
  const card = read("../src/components/task/TaskCardRows.tsx");
  assert.doesNotMatch(card, /TaskQuestionCard|TaskPendingAskCard|ActionApprovalCard/, "卡片只画徽章，不折叠成普通待办");
});