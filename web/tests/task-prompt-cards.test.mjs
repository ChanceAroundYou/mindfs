// 任务对话里的提问卡与「待处理时挡输入」的判定（WP0）。
//
// 单独成文件：conversation-view.test.mjs 负责留言流/气泡/输入框，本文件负责
// question 专用卡与挡输入判定。审批卡已随 S9 退役（见 task-pending-ask.test.mjs），
// 这里只钉住「human_gate 活动行不画审批控件」。两者都超过 500 行就违反 file-size 硬线。

import assert from "node:assert/strict";
import path from "node:path";
import fs from "./source-map-fs.mjs";
import React from "react";
import { renderToString } from "react-dom/server";
import { test } from "vitest";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ActivityMessage } from "../src/components/task/ActivityMessage.tsx";
import { pendingTaskPrompt } from "../src/shared/activityModel.ts";

const render = (node) => renderToString(React.createElement(I18nProvider, null, node));

const baseActivity = {
  id: "a1",
  task_id: "task-1",
  type: "agent_reply",
  author: "agent",
  role: "agent",
  body: "正在准备执行工作流...",
  workflow_choice: "empty",
  created_at: "2026-11-12T08:00:00Z",
};

// ask_user 事件落到任务对话后必须是一张可回答的卡，而不是普通 agent 气泡。
test("ActivityMessage renders a waiting question as an answerable card", () => {
  const html = render(
    React.createElement(ActivityMessage, {
      activity: {
        ...baseActivity,
        type: "question",
        role: "agent",
        status: "waiting_user",
        body: "需要确认：继续执行吗？",
        session_key: "s-1",
        tool_use_id: "tool-1",
        payload_json: JSON.stringify({
          tool_use_id: "tool-1",
          agent: "claude",
          questions: [{ question: "继续执行吗？", options: [{ label: "继续" }, { label: "停止" }] }],
        }),
      },
      rootId: "root-1",
      onAnswerQuestion: () => {},
    }),
  );
  assert.match(html, /data-testid="task-question-card"/);
  assert.match(html, /继续执行吗？/);
  assert.match(html, /继续/);
  assert.match(html, /停止/);
});

// S9 起审批不在对话流里画：human_gate 活动行只当可读系统消息，
// 批准/驳回在任务详情的统一 pending_asks 卡上（见 task-pending-ask.test.mjs）。
test("ActivityMessage renders a waiting human gate as a readable row, without approval buttons", () => {
  const html = render(
    React.createElement(ActivityMessage, {
      activity: {
        ...baseActivity,
        type: "human_gate",
        role: "system",
        status: "waiting_user",
        body: "等待你确认：确认可以上线",
        payload_json: JSON.stringify({ prompt: "确认可以上线", graph_node_id: "gate", node_id: "nr-1" }),
      },
    }),
  );
  assert.match(html, /确认可以上线/, "审批问题在对话流里仍可读");
  assert.doesNotMatch(html, /task-human-gate/, "旧审批卡控件已退役");
  assert.doesNotMatch(html, /task-pending-ask-approve/, "对话流不画批准/驳回");
});

// 暂停态同理：输入栏给恢复入口，审批入口不随暂停态出现在对话流里。
test("a paused task still shows no approval controls in the conversation", () => {
  const html = render(
    React.createElement(ActivityMessage, {
      activity: {
        ...baseActivity,
        type: "human_gate",
        role: "system",
        status: "waiting_user",
        payload_json: JSON.stringify({ prompt: "确认可以上线", node_id: "gate" }),
      },
      paused: true,
      onResumeTask: () => {},
    }),
  );
  assert.doesNotMatch(html, /task-human-gate-resume/, "恢复入口在输入栏，不在审批卡里");
  assert.doesNotMatch(html, /task-pending-ask-approve/);
});

test("pendingTaskPrompt picks the oldest unanswered prompt and ignores answered ones", () => {
  const answered = {
    ...baseActivity,
    id: "q-old",
    type: "question",
    status: "completed",
    payload_json: JSON.stringify({ questions: [{ question: "旧" }], answers: { q_0: "好" } }),
  };
  const waiting = {
    ...baseActivity,
    id: "q-new",
    type: "question",
    status: "waiting_user",
    payload_json: JSON.stringify({ questions: [{ question: "新" }] }),
  };
  const gate = {
    ...baseActivity,
    id: "g-1",
    type: "human_gate",
    status: "waiting_user",
    payload_json: JSON.stringify({ prompt: "确认" }),
  };
  assert.equal(pendingTaskPrompt([answered]), null);
  assert.equal(pendingTaskPrompt([answered, waiting, gate])?.id, "q-new");
  assert.equal(pendingTaskPrompt([answered, gate])?.id, "g-1");
  assert.equal(pendingTaskPrompt([]), null);
});

test("pendingTaskPrompt tolerates malformed payload JSON", () => {
  const broken = {
    ...baseActivity,
    id: "q-broken",
    type: "question",
    status: "waiting_user",
    payload_json: "{not json",
  };
  assert.equal(pendingTaskPrompt([broken])?.id, "q-broken");
});

// 审批提交错误由统一 Ask 卡展示，对话流不再有 gate 错误通道。
test("pending-ask card owns the approval submission error channel", () => {
  const card = fs.readFileSync(
    path.resolve(import.meta.dirname, "../src/components/task/TaskPendingAskCard.tsx"),
    "utf8",
  );
  assert.match(card, /data-testid="task-pending-ask-error"/);
  const message = fs.readFileSync(
    path.resolve(import.meta.dirname, "../src/components/task/ActivityMessage.tsx"),
    "utf8",
  );
  assert.doesNotMatch(message, /TaskHumanGateCard/, "对话流不再画审批卡，也就没有它的错误槽");
});

test("the shared ask card shows submit failures instead of swallowing them", () => {
  const source = fs.readFileSync(
    path.resolve(import.meta.dirname, "../src/components/session/AskUserQuestionCard.tsx"),
    "utf8",
  );
  assert.match(source, /data-testid="ask-user-submit-error"/);
  assert.match(source, /setSubmitError\(err instanceof Error \? err\.message : String\(err\)\)/);
});

test("a decided gate does not keep showing a stale error", () => {
  const html = render(
    React.createElement(ActivityMessage, {
      activity: {
        ...baseActivity,
        type: "human_gate",
        role: "system",
        status: "completed",
        payload_json: JSON.stringify({ prompt: "确认", node_id: "gate", decision: "approve" }),
      },
      promptError: "stale",
    }),
  );
  assert.doesNotMatch(html, /stale/);
});

test("useTaskActivities owns the answer write only", () => {
  const hook = fs.readFileSync(
    path.resolve(import.meta.dirname, "../src/hooks/useTaskActivities.ts"),
    "utf8",
  );
  // 回答必须走会话 WS（与 SessionViewer 同一条链路）；审批不在这里 —— 它走
  // services/task/pendingAsk 的统一端点。组件层不得直接 import services
  // （reviewer-architecture-rules）。
  assert.match(hook, /sessionService\.answerQuestion\(/);
  assert.doesNotMatch(hook, /postTaskHumanGate\(/, "hook 不再持有审批写入");
  assert.match(hook, /applyActivityUpdated\(prev, activity\.id, \{/);
});