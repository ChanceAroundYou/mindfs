import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider, translateNow } from "../src/i18n/index.tsx";
import { TaskCardRows } from "../src/components/task/TaskCardRows.tsx";
import { taskPendingApprovalBadge } from "../src/components/task/pendingApprovalModel.ts";

// 任务卡的「等你动手」角标：工作流 human_gate 审批 / Router 提问的合一口径。
// router_ask 只认 type=question，审批卡是 type=human_gate —— 没有这个字段，看板上
// 审批完全不可见。这里钉住：纯函数映射、gate 与 question 的图标/文案分源、gate 优先。

const baseTask = {
  id: "task-1",
  root_id: "root-1",
  status: "waiting_user",
  created_at: "2026-12-07T10:00:00Z",
  updated_at: "2026-12-07T10:00:00Z",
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

test("pendingApproval 纯函数：缺失返回 null，gate/question 映射到不同 key", () => {
  assert.equal(taskPendingApprovalBadge(null), null);
  assert.equal(taskPendingApprovalBadge(undefined), null);
  assert.equal(taskPendingApprovalBadge({}), null);
  assert.equal(taskPendingApprovalBadge({ pending_approval: undefined }), null);

  const gate = taskPendingApprovalBadge({
    pending_approval: {
      kind: "gate",
      activity_id: "wf-gate",
      title: "是否发布到 fn？",
      node_name: " 发布 ",
    },
  });
  assert.equal(gate.key, "human_gate");
  assert.equal(gate.kind, "gate");
  assert.equal(gate.activityId, "wf-gate");
  assert.equal(gate.nodeName, "发布");

  const question = taskPendingApprovalBadge({
    pending_approval: { kind: "question", activity_id: "q-1", title: "走哪个？" },
  });
  assert.equal(question.key, "router_question");
  assert.equal(question.kind, "question");
});

test("human_gate 审批在任务卡上有专属文案；待审批存在时卡片出现该文案", () => {
  const gateLabel = translateNow("task.pendingApprovalGateTitle", { node: "发布" });
  const html = cardHtml({
    ...baseTask,
    pending_approval: { kind: "gate", activity_id: "wf-gate", node_name: "发布" },
  });
  assert.ok(html.includes(gateLabel), `gate badge label missing from card html`);
});

test("没有待审批的任务卡不出现审批文案", () => {
  const gateLabel = translateNow("task.pendingApprovalGate");
  const html = cardHtml({ ...baseTask });
  assert.ok(!html.includes(gateLabel), "plain task unexpectedly shows gate badge");
});

function loadTaskHandlers() {
  const sourcePath = path.resolve(import.meta.dirname, "../src/app/realtimeWsTaskHandlers.ts");
  const compiled = ts.transpileModule(fs.readFileSync(sourcePath, "utf8"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = { exports: {}, module: { exports: {} }, require: (id) => {
    if (id.includes("net/error")) return { reportError: () => {} };
    if (id.includes("indexFlight")) return { invalidateTaskIndex: () => {} };
    return {};
  } };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

test("task.updated：待审批从无到有响 intervene，同一 activity_id 重复下发不重响", () => {
  const mod = loadTaskHandlers();
  const sounds = [];
  const makeCtx = (prevActivityId) => ({
    refs: {
      currentRootIdRef: { current: "root" },
      currentRootNodeIdRef: { current: "" },
      taskDetailsByIdRef: {
        current: prevActivityId
          ? { task_1: { task: { id: "task_1", pending_approval: { activity_id: prevActivityId } }, events: [] } }
          : {},
      },
      workspaceOpenRef: { current: false },
    },
    setters: { setTaskSessionErrorDialog: () => {} },
    actions: {
      applyTaskDetails: () => {},
      pruneTaskDetails: () => {},
      refreshTaskWorktree: () => {},
      refreshWorkspaceBoard: () => {},
      playNotificationSound: (kind) => sounds.push(kind),
    },
    values: { t: (key) => key },
  });
  const payload = (activityId, root) => ({
    root_id: "root",
    task: { id: "task_1", updated_at: "2026-12-07T10:00:00Z", pending_approval: { kind: "gate", activity_id: activityId } },
  });

  // 首次出现：prev 为空，next=wf-gate → 响。
  mod.createRealtimeWsTaskHandlers(makeCtx(""))["task.updated"]({}, payload("wf-gate"));
  assert.deepEqual(sounds, ["intervene"], "审批从无到有必须响一声 intervene");

  // 同一 activity_id 随 meta 重复下发：不重响。
  mod.createRealtimeWsTaskHandlers(makeCtx("wf-gate"))["task.updated"]({}, payload("wf-gate"));
  assert.deepEqual(sounds, ["intervene"], "同一审批重复下发不能重响");

  // 新的 activity_id（换了一个审批）：再响。
  mod.createRealtimeWsTaskHandlers(makeCtx("wf-gate"))["task.updated"]({}, payload("wf-gate-2"));
  assert.deepEqual(sounds, ["intervene", "intervene"], "换了审批要再响");

  // 答完清空：next 为空不响。
  mod.createRealtimeWsTaskHandlers(makeCtx("wf-gate"))["task.updated"]({}, {
    root_id: "root",
    task: { id: "task_1", updated_at: "2026-12-07T10:05:00Z" },
  });
  assert.equal(sounds.length, 2, "审批消失不该响");
});

test("task.updated：pending_asks 仅新增 ask 时提示，移除后不误响", () => {
  const mod = loadTaskHandlers();
  const sounds = [];
  const run = (previousAsks, nextAsks) => {
    const ctx = {
      refs: {
        currentRootIdRef: { current: "root" },
        currentRootNodeIdRef: { current: "" },
        taskDetailsByIdRef: { current: { task_1: { task: { id: "task_1", pending_asks: previousAsks }, events: [] } } },
        workspaceOpenRef: { current: false },
      },
      actions: {
        applyTaskDetails: () => {}, pruneTaskDetails: () => {}, refreshTaskWorktree: () => {},
        refreshWorkspaceBoard: () => {}, playNotificationSound: (kind) => sounds.push(kind),
      },
      values: { t: (key) => key },
    };
    mod.createRealtimeWsTaskHandlers(ctx)["task.updated"]({}, {
      root_id: "root", task: { id: "task_1", pending_asks: nextAsks },
    });
  };
  run([{ id: "ask-1" }], [{ id: "ask-1" }]);
  run([{ id: "ask-1" }], []);
  assert.deepEqual(sounds, [], "replay and removal do not notify");
  run([{ id: "ask-1" }], [{ id: "ask-1" }, { id: "ask-2" }]);
  assert.deepEqual(sounds, ["intervene"], "an actually new ask notifies");
});

