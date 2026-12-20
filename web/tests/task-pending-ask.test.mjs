// 统一 Ask：任务详情里审批与提问只有一个入口（S9 / 计划第十章 10.5）。
//
// 这一份取代原来的 task-human-gate-card.test.mjs 与 run-timeline-human-gate.test.mjs：
// 那两份钉的是「审批长在 HumanGate 卡上、批准/退回按钮长在 NodeRun 行上」，
// 这两个控件已经删掉了。这里钉住替代后的形状：
//
// - 回答入口只有 TaskPendingAskCard，数据来自 task.pending_asks；
// - 请求打统一端点 `/api/tasks/{id}/pending-asks/{askId}/answer`，动作只有
//   approve / reject / answer；
// - 对话流与运行视图都不再出现审批按钮。

import assert from "node:assert/strict";
import { readFileSync, existsSync } from "node:fs";
import React from "react";
import { renderToString } from "react-dom/server";
import { test } from "vitest";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskPendingAskCard } from "../src/components/task/TaskPendingAskCard.tsx";

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");
const render = (node) => renderToString(React.createElement(I18nProvider, null, node));

const taskWith = (pending_asks) => ({
  id: "task_1",
  root_id: "root_1",
  name: "任务",
  status: "pending",
  pending_asks,
});

test("审批类 ask 渲染批准/驳回，走统一动作词表", () => {
  const html = render(
    React.createElement(TaskPendingAskCard, {
      task: taskWith([
        { id: "ask_1", kind: "approval", source: "workflow_gate", action_summary: "确认可以上线", node_id: "gate" },
      ]),
    }),
  );
  assert.match(html, /data-testid="task-pending-asks"/);
  assert.match(html, /data-testid="task-pending-ask-approve"/);
  assert.match(html, /data-testid="task-pending-ask-reject"/);
  assert.match(html, /确认可以上线/);
  assert.match(html, /data-testid="task-pending-ask-note"/, "附言入口在统一卡上，不在节点行上");
});

test("提问类 ask 复用 AskUserQuestionCard，不另写一套答题控件", () => {
  const html = render(
    React.createElement(TaskPendingAskCard, {
      task: taskWith([
        {
          id: "ask_2",
          kind: "question",
          source: "router",
          questions: [{ question: "先做哪个？", header: "拍板", options: [{ label: "A" }, { label: "B" }] }],
        },
      ]),
    }),
  );
  assert.match(html, /ask-user-state/, "提问卡仍是会话那一份实现");
  assert.match(html, /先做哪个？/);
  assert.doesNotMatch(html, /task-pending-ask-approve/, "提问不画批准/驳回");
});

test("kind 缺省时按有没有 questions 判定，不因后端少给一个字段就没入口", () => {
  const question = render(
    React.createElement(TaskPendingAskCard, {
      task: taskWith([{ id: "ask_3", source: "session", questions: [{ question: "继续吗？" }] }]),
    }),
  );
  assert.match(question, /ask-user-state/, "缺 kind 也走同一张答题卡");
  const approval = render(
    React.createElement(TaskPendingAskCard, { task: taskWith([{ id: "ask_4", source: "router" }]) }),
  );
  assert.match(approval, /data-testid="task-pending-ask-approve"/);
});

test("没有 pending_asks 就不渲染任何回答入口", () => {
  const html = render(React.createElement(TaskPendingAskCard, { task: taskWith([]) }));
  assert.doesNotMatch(html, /data-testid="task-pending-asks"/);
});

test("回答只打统一端点，动作词表只有 approve/reject/answer", () => {
  const service = read("../src/services/task/pendingAsk.ts");
  assert.match(service, /\/pending-asks\/\$\{encodeURIComponent\(askId\)\}\/answer/);
  assert.match(service, /action: input\.action/);
  assert.match(service, /export type PendingAskAnswerAction = "approve" \| "reject" \| "answer"/);
  // 空附言必须整键省略：后端把「有 note」当作用户真留了话。
  assert.match(service, /trimmedNote \? \{ note: trimmedNote \} : \{\}/);
  // 旧端点只在统一路由缺失（404）时兜底，不是常驻分支。
  assert.match(service, /error\.status === 404/);
  // 提问答案的旧入口按 activity id 收口，统一路由未部署时兜底。
  assert.match(service, /\/activities\/\$\{encodeURIComponent\(askId\)\}\/answer/);
  // 「/human-gate`」是旧审批兜底分支的 URL 模板；该端点已随统一端点下线，模板必须消失。
  assert.equal(service.split("/human-gate`").length - 1, 0, "旧审批端点 human-gate 不再有兜底模板");
});

test("旧 HumanGate 控件与服务彻底移出代码库", () => {
  assert.ok(!existsSync(new URL("../src/components/task/TaskHumanGateCard.tsx", import.meta.url)));
  assert.ok(!existsSync(new URL("../src/services/task/humanGate.ts", import.meta.url)));
  for (const file of ["../src/components/task/ActivityMessage.tsx", "../src/hooks/useTaskActivities.ts"]) {
    const source = read(file);
    assert.doesNotMatch(source, /TaskHumanGateCard|postTaskHumanGate/, `${file} 不再引用旧审批链路`);
  }
});

test("运行视图不再暴露审批按钮，节点详情只指向会话", () => {
  for (const file of [
    "../src/components/task/RunNodeRunRow.tsx",
    "../src/components/task/RunTimeline.tsx",
    "../src/components/task/NodeDetail.tsx",
    "../src/components/task/RunGraphView.tsx",
    "../src/components/task/RunViewEntry.tsx",
    "../src/components/task/useRunViewEntry.ts",
  ]) {
    const source = read(file);
    assert.doesNotMatch(source, /onDecideGate|human-gate-approve|human-gate-reject/, `${file} 无审批入口`);
  }
  const detail = read("../src/components/task/NodeDetail.tsx");
  assert.match(detail, /data-testid="node-current-session"/, "节点详情指向会话转录");
});