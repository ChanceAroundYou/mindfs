// T4：统一待办入口不得吞并三类决策的独立语义。
//
// S9 起对话流只画 Router 会话转录 + 留言队列；三类决策全部收口到任务详情的
// 统一 pending_asks 卡（TaskPendingAskCard），按时间嵌入消息流：
// - Router question / Agent 提问 → 同一张卡里渲染 AskUserQuestionCard，
//   回答走统一端点的 `answer` 动作（会话时间线的答题路径不变）；
// - workflow human_gate / 节点审批 → 同一张卡里的 approve/reject 按钮；
// - 受保护动作 approval → 会话审批区与全局待办共用统一 AskCard（不再有独立 ActionApprovalCard）。
//
// 卡片待办徽章只是投影，不接管这些动作绑定，也不替代服务端校验。

import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskPendingAskCard } from "../src/components/task/TaskPendingAskCard.tsx";

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");
const render = (node) =>
  renderToString(React.createElement(I18nProvider, { initialLocale: "zh-CN" }, node));

const task = (pending_asks) => ({
  id: "task-1",
  root_id: "root-1",
  pending_asks,
});

test("question 类 pending ask 渲染答题卡，回答走统一 answer 动作", () => {
  const html = render(
    React.createElement(TaskPendingAskCard, {
      task: task([
        {
          id: "q1",
          source: "router",
          kind: "question",
          session_key: "sk-1",
          tool_call_id: "tc-1",
          questions: [{ id: "qa", question: "先做哪个？", header: "拍板", options: [{ label: "A" }, { label: "B" }] }],
        },
      ]),
      rootId: "root-1",
    }),
  );
  assert.match(html, /data-testid="task-pending-ask"[^>]*data-kind="question"/);
  assert.match(html, /先做哪个？/);
  // 答题 UI 就是会话里那张卡（AskUserQuestionCard），不是任务侧另写一套。
  assert.match(html, /data-testid="ask-user-state"/);
  // 专用提问卡已退役：问题只从 pending_asks 来。
  assert.ok(!existsSync(new URL("../src/components/task/TaskQuestionCard.tsx", import.meta.url)));
  const card = read("../src/components/task/TaskPendingAskCard.tsx");
  assert.match(card, /<AskCard/);
  assert.match(read("../src/components/ask/AskCard.tsx"), /<AskUserQuestionCard/);
  const view = read("../src/components/task/ConversationView.tsx");
  assert.doesNotMatch(view, /TaskQuestionCard|onAnswerQuestion/);
});

test("human_gate 审批渲染 approve/reject，批准问题原文进待办卡", () => {
  const html = render(
    React.createElement(TaskPendingAskCard, {
      task: task([
        {
          id: "g1",
          source: "workflow_gate",
          kind: "approval",
          node_id: "node-1",
          action_summary: "批准「部署到 staging」？",
        },
      ]),
      rootId: "root-1",
    }),
  );
  assert.match(html, /data-testid="task-pending-ask"[^>]*data-kind="approval"/);
  assert.match(html, /批准「部署到 staging」？/);
  assert.match(html, /data-testid="task-pending-ask-approve"/);
  assert.match(html, /data-testid="task-pending-ask-reject"/);
  const card = read("../src/components/task/TaskPendingAskCard.tsx");
  assert.match(card, /AskCard/);
  assert.doesNotMatch(card, /postTaskHumanGate/);
  const askCard = read("../src/components/ask/AskCard.tsx");
  assert.match(askCard, /await onAnswer/);
  assert.equal(html.match(/type="radio"/g)?.length, 2);
  assert.doesNotMatch(html, /type="radio"[^>]*checked/);
});

test("审批问题原文进 pending ask；会话审批改由统一 AskCard 承接", () => {
  const hook = read("../src/components/task/useTaskPendingAsks.ts");
  assert.match(hook, /task\.pending_asks/);
  const service = read("../src/services/task/pendingAsk.ts");
  assert.match(service, /action: input\.action/);
  // 会话审批不再走旧 ActionApprovalCard；会话页与全局待办共用 AskCard。
  const timeline = read("../src/components/session/SessionViewerTimeline.tsx");
  assert.doesNotMatch(timeline, /ActionApprovalCard|approvalFromMeta/);
  const sessionApprovals = read("../src/components/session/SessionPendingApprovals.tsx");
  assert.match(sessionApprovals, /AskCard/);
  assert.match(sessionApprovals, /selectSessionPendingAsks/);
});

test("待办模型/卡片徽章不接管三类决策组件", () => {
  const model = read("../src/components/task/taskTodoModel.ts");
  assert.doesNotMatch(model, /TaskQuestionCard|TaskPendingAskCard|ActionApprovalCard/);
  const card = read("../src/components/task/TaskCardRows.tsx");
  assert.doesNotMatch(card, /TaskQuestionCard|TaskPendingAskCard|ActionApprovalCard/, "卡片只画徽章，不折叠成普通待办");
});