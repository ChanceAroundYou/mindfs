// 任务对话 = 公开任务对话 + 留言队列（S9 / 计划 §7、§16.4）。
//
// 旧的 TaskActivity 时间线整体退役：历史对话读
// `GET /api/tasks/{id}/conversation`，新留言打
// `POST /api/tasks/{id}/messages`（可能直接派发、也可能排队），排队留言
// 可取消 / RunNow；提问与审批统一走 pending_asks（见 task-pending-ask.test.mjs）。
//
// 组件层禁止 import services（reviewer-architecture-rules.test.mjs），所以数据层
// 的行为只能在这里单独验证：URL 必须带 root_id（后端缺它会 400），POST 必须把
// body 与工作流引用一起发出去，且错误文案要能原样回到调用方。

import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import React from "react";
import { renderToString } from "react-dom/server";
import { test } from "vitest";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ConversationMessages } from "../src/components/task/ConversationView.tsx";
import { TranscriptMessage } from "../src/components/task/TranscriptMessage.tsx";
import { QueuedMessageList } from "../src/components/task/QueuedMessageList.tsx";
import {
  visibleTranscriptTurns,
  orderedTaskMessages,
  canSendTaskMessage,
} from "../src/shared/taskMessages.ts";

const ROOT = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), "utf8");

const render = (node) =>
  renderToString(React.createElement(I18nProvider, { initialLocale: "zh-CN" }, node));

// ── 服务层：端点/参数/错误透传 ─────────────────────────────────────────────

function loadTaskMessagesModule({ response, reject } = {}) {
  const file = path.join(ROOT, "src/services/task/taskMessages.ts");
  const compiled = ts.transpileModule(fs.readFileSync(file, "utf8"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const calls = [];
  const sandbox = {
    exports: {},
    module: { exports: {} },
    console,
    URLSearchParams,
    require: (name) => {
      if (name.includes("net/base")) {
        return {
          appURL: (p, params, nodeId) => {
            const query = params ? `?${params.toString()}` : "";
            calls.push({ kind: "path", path: p, params, query, nodeId });
            return `/app${p}${query}`;
          },
        };
      }
      if (name.includes("net/api")) {
        return {
          protectedJSON: async (url, init) => {
            calls.push({ kind: "request", url, init });
            if (reject) throw reject;
            return response;
          },
        };
      }
      throw new Error(`unexpected require: ${name}`);
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: file });
  return { service: sandbox.exports, calls };
}

test("listTaskMessages scopes the request to the root and forwards the node", async () => {
  const { service, calls } = loadTaskMessagesModule({ response: { messages: [{ id: "m1" }] } });

  const messages = await service.listTaskMessages("task-1", "root-1", "node-9");

  assert.equal(calls[0].kind, "path");
  assert.equal(calls[0].path, "/api/tasks/task-1/messages");
  assert.equal(new URLSearchParams(calls[0].params).get("root_id"), "root-1");
  assert.equal(calls[0].nodeId, "node-9");
  assert.equal(calls[1].url, "/app/api/tasks/task-1/messages?root_id=root-1");
  assert.deepEqual(messages, [{ id: "m1" }]);
});

test("listTaskMessages rejects a missing root instead of letting the backend 400", async () => {
  const { service } = loadTaskMessagesModule({ response: { messages: [] } });
  await assert.rejects(() => service.listTaskMessages("task-1", ""), /root_id required/);
});

test("createTaskMessage posts the full message contract", async () => {
  const { service, calls } = loadTaskMessagesModule({
    response: {
      message: { id: "m1", task_id: "task-1", root_id: "root-1", body: "go", state: "queued", target_kind: "router" },
      queued: true,
    },
  });

  const result = await service.createTaskMessage("task-1", "root-1", {
    body: "  go  ",
    workflowChoice: "specified",
    workflowVersionId: "wf-7",
    agent: "claude",
    model: "sonnet[1m]",
    effort: "high",
    fastService: "off",
    agentMode: "plan",
    clientMessageId: "client-1",
  });

  const request = calls.find((call) => call.kind === "request");
  assert.equal(calls[0].path, "/api/tasks/task-1/messages");
  assert.equal(request.url, "/app/api/tasks/task-1/messages");
  assert.equal(String(request.init.method).toUpperCase(), "POST");
  assert.equal(request.init.headers["Content-Type"], "application/json");
  assert.deepEqual(JSON.parse(request.init.body), {
    root_id: "root-1",
    body: "go",
    workflow_choice: "specified",
    workflow_version_id: "wf-7",
    agent: "claude",
    model: "sonnet[1m]",
    effort: "high",
    fast_service: "off",
    agent_mode: "plan",
    client_message_id: "client-1",
  });
  assert.equal(result.queued, true);
  assert.equal(result.message.id, "m1");
});

test("createTaskMessage omits unset execution fields and surfaces the backend error", async () => {
  const ok = loadTaskMessagesModule({ response: { message: { id: "m1" }, queued: false } });
  await ok.service.createTaskMessage("task-1", "root-1", { body: "go" });
  assert.deepEqual(Object.keys(JSON.parse(ok.calls.find((call) => call.kind === "request").init.body)).sort(), [
    "body",
    "root_id",
  ]);

  const failing = loadTaskMessagesModule({ reject: new Error("router busy") });
  await assert.rejects(
    () => failing.service.createTaskMessage("task-1", "root-1", { body: "go" }),
    /router busy/,
  );
});

test("cancelTaskMessage deletes the unconsumed message", async () => {
  const { service, calls } = loadTaskMessagesModule({ response: {} });
  await service.cancelTaskMessage("task-1", "root-1", "m-1", "node-9");
  assert.equal(calls[0].path, "/api/tasks/task-1/messages/m-1");
  assert.equal(calls[0].nodeId, "node-9");
  const request = calls.find((call) => call.kind === "request");
  assert.equal(String(request.init.method).toUpperCase(), "DELETE");
});

test("fetchTaskConversation pages with before_seq and limit", async () => {
  const { service, calls } = loadTaskMessagesModule({
    response: {
      session_key: "sk-1",
      model: "sonnet",
      status: "idle",
      turns: [{ seq: 3, role: "user", text: "hi" }],
    },
  });

  const transcript = await service.fetchTaskConversation("task-1", "root-1", {
    beforeSeq: 10,
    limit: 50,
  });

  assert.equal(calls[0].path, "/api/tasks/task-1/conversation");
  assert.equal(new URLSearchParams(calls[0].params).get("root_id"), "root-1");
  assert.equal(new URLSearchParams(calls[0].params).get("before_seq"), "10");
  assert.equal(new URLSearchParams(calls[0].params).get("limit"), "50");
  assert.deepEqual(Object.keys(transcript), ["turns"]);
  assert.equal(transcript.turns.length, 1);
});

test("the message service never touches the retired /activities endpoints", () => {
  const source = read("src/services/task/taskMessages.ts");
  assert.doesNotMatch(source, /appURL\(`\/api\/tasks\/[^`]*\/activities/);
});

// ── 共享纯逻辑：转录过滤 / 队列排序 / 发送守卫 ────────────────────────────

test("visibleTranscriptTurns keeps only user/assistant text turns, ordered by seq", () => {
  const turns = visibleTranscriptTurns([
    { seq: 2, role: "assistant", text: "reply" },
    { seq: 1, role: "user", text: "question" },
    { seq: 3, role: "system", text: "internal brief" },
    { seq: 4, role: "", text: "ignored" },
    { seq: 5, role: "user", text: "   " },
  ]);
  assert.deepEqual(
    turns.map((turn) => [turn.seq, turn.kind]),
    [
      [1, "user"],
      [2, "assistant"],
    ],
  );
});

test("orderedTaskMessages sorts the queue by created_at", () => {
  const ordered = orderedTaskMessages([
    { id: "b", created_at: "2026-12-19T10:00:02Z" },
    { id: "a", created_at: "2026-12-19T10:00:01Z" },
  ]);
  assert.deepEqual(
    ordered.map((message) => message.id),
    ["a", "b"],
  );
  assert.deepEqual(orderedTaskMessages(undefined), []);
});

test("canSendTaskMessage blocks empty bodies, unspec'd workflows and in-flight sends", () => {
  assert.equal(canSendTaskMessage({ body: "  ", hasAttachments: false }), false);
  assert.equal(canSendTaskMessage({ body: "", hasAttachments: true }), true);
  assert.equal(
    canSendTaskMessage({ body: "go", workflowChoice: "specified", workflowVersionId: "" }),
    false,
  );
  assert.equal(
    canSendTaskMessage({ body: "go", workflowChoice: "specified", workflowVersionId: "wf-1" }),
    true,
  );
  assert.equal(canSendTaskMessage({ body: "go", sending: true }), false);
});

// ── 组件渲染 ───────────────────────────────────────────────────────────────

test("TranscriptMessage: user bubble right, Router reply left with header", () => {
  const user = render(
    React.createElement(TranscriptMessage, { turn: { seq: 1, kind: "user", text: "你好" }, locale: "zh-CN" }),
  );
  assert.match(user, /data-testid="transcript-message-user"/);
  assert.match(user, /你好/);

  const assistant = render(
    React.createElement(
      TranscriptMessage,
      { turn: { seq: 2, kind: "assistant", agent: "claude", model: "sonnet", text: "收到" }, locale: "zh-CN" },
    ),
  );
  assert.match(assistant, /data-testid="transcript-message-assistant"/);
  assert.match(assistant, /Router/);
  assert.match(assistant, /claude/);
  assert.match(assistant, /sonnet/);
  assert.match(assistant, /收到/);
});

test("QueuedMessageList renders rows with cancel and run-now; empty queue renders nothing", () => {
  const messages = [
    { id: "m1", task_id: "task-1", root_id: "root-1", body: "第一条", state: "queued", created_at: "2026-12-19T10:00:01Z" },
    { id: "m2", task_id: "task-1", root_id: "root-1", body: "第二条", state: "queued", created_at: "2026-12-19T10:00:02Z" },
  ];
  const html = render(
    React.createElement(QueuedMessageList, {
      messages,
      cancellingId: null,
      runningNow: false,
      locale: "zh-CN",
      onCancel() {},
      onRunNow() {},
    }),
  );
  assert.match(html, /data-testid="task-message-queue"/);
  assert.equal((html.match(/data-testid="queued-message"/g) || []).length, 2);
  assert.match(html, /第一条/);
  assert.match(html, /第二条/);
  assert.match(html, /data-testid="task-queue-run-now"/);
  assert.match(html, /立即执行|Run now/);
  assert.equal((html.match(/data-testid="queued-message-cancel"/g) || []).length, 2);
  assert.match(html, /取消|Cancel/);
  assert.equal(render(
    React.createElement(QueuedMessageList, {
      messages: [],
      cancellingId: null,
      runningNow: false,
      locale: "zh-CN",
      onCancel() {},
      onRunNow() {},
    }),
  ), "");
});

test("ConversationMessages renders turns in order plus empty/loading/error/paused states", () => {
  const turns = [
    { seq: 1, kind: "user", text: "问题" },
    { seq: 2, kind: "assistant", text: "回答" },
  ];
  const html = render(
    React.createElement(ConversationMessages, { turns, locale: "zh-CN" }),
  );
  assert.match(html, /data-testid="conversation-messages"/);
  assert.ok(html.indexOf("问题") < html.indexOf("回答"), "turns render in seq order");

  assert.match(render(React.createElement(ConversationMessages, { turns: [], locale: "zh-CN" })), /data-testid="conversation-empty"/);
  assert.match(render(React.createElement(ConversationMessages, { turns: [], locale: "zh-CN", loading: true })), /data-testid="conversation-loading"/);
  assert.match(
    render(React.createElement(ConversationMessages, { turns: [], locale: "zh-CN", error: "boom", onReload() {} })),
    /data-testid="conversation-error"/,
  );
  assert.doesNotMatch(
    render(React.createElement(ConversationMessages, { turns: [], locale: "zh-CN", paused: true, onResumeTask() {} })),
    /data-testid="conversation-paused"/,
  );
});

// ── 接线守卫：hook / WS / 组件数据源 ───────────────────────────────────────

test("useTaskTranscript refetches on task.updated / decision / reconnect, 404 means empty", () => {
  const hook = read("src/hooks/useTaskTranscript.ts");
  assert.match(hook, /subscribeEvents/);
  assert.match(hook, /event\.type === "ws\.reconnected"/);
  assert.match(hook, /event\.type === "task\.updated"/);
  assert.match(hook, /event\.type === "task\.router\.decision"/);
  assert.match(hook, /status === 404/, "missing task is normal, not an error");
  assert.doesNotMatch(hook, /event\.type === "task\.activity/);
});

test("useTaskMessageQueue cancels and dispatches through the control plane", () => {
  const hook = read("src/hooks/useTaskMessageQueue.ts");
  assert.match(hook, /cancelTaskMessage\(taskId, rootId, message\.id, nodeId\)/);
  assert.match(hook, /runTaskNow\(rootId, taskId, nodeId\)/, "RunNow reuses the task control plane");
  assert.match(hook, /subscribeEvents/);
  assert.match(hook, /event\.type !== "task\.updated"/);
  assert.doesNotMatch(hook, /event\.type === "task\.activity/);
});

test("ConversationView drives the conversation from transcript + queue + sender", () => {
  const view = read("src/components/task/ConversationView.tsx");
  assert.match(view, /useTaskTranscript\(\{ rootId, taskId, nodeId \}\)/);
  assert.match(view, /useTaskMessageQueue\(\{ rootId, taskId, nodeId \}\)/);
  assert.match(view, /useTaskMessageSend\(\)/);
  assert.match(view, /<TranscriptMessage/);
  assert.match(view, /<QueuedMessageList/);
  assert.match(view, /<TaskMessageInput/);
  // 提问/审批不再置顶：统一走 TaskPendingAskCard（pending_asks）。
  assert.doesNotMatch(view, /TaskQuestionCard|TaskHumanGateCard|onAnswerQuestion/);
  // 旧 Activity 时间线整体退役：不再订阅、不再读服务。
  assert.doesNotMatch(view, /useTaskActivities|services\/activities/);
  assert.doesNotMatch(view, /event\.type === "task\.activity/);
});

test("the conversation composer no longer blocks on pending asks", () => {
  // §7.2：ask 挂着时新留言照常进队列，优先级由 Router 定；输入框不再被挡。
  const view = read("src/components/task/ConversationView.tsx");
  assert.doesNotMatch(view, /pendingPrompt/, "composer blocking retired with the Activity model");
  // 只有任务终态才换掉输入框（conversation-disabled 提示）。
  assert.match(view, /\{disabled \? \([\s\S]{0,600}?data-testid="conversation-disabled"[\s\S]{0,600}?\) : \([\s\S]{0,300}?<TaskMessageInput/);
});

test("TaskDetailPanel integrates ConversationView with the right props", () => {
  const panel = read("src/components/task/TaskDetailPanel.tsx");
  assert.match(panel, /<ConversationView/);
  assert.match(panel, /taskId=\{task\.id\}/);
  assert.match(panel, /rootId=\{task\.root_id\}/);
  // 概况与执行详情均使用同一导航回调；对话流内联渲染转录。
  assert.match(panel, /<TaskHighlights[^>]*onOpenSession=\{onOpenSession\}/);
  assert.match(panel, /<TaskInspectEntries[\s\S]*?onOpenSession=\{onOpenSession\}/);
  assert.doesNotMatch(panel, /<ConversationView[^>]*onOpenSession=/);
  assert.doesNotMatch(panel, /<TaskPendingAskCard/);
  assert.match(panel, /<ConversationView\s+task=\{task\}/);
});

test("TaskDetailPanel does not import from services directly", () => {
  const panel = read("src/components/task/TaskDetailPanel.tsx");
  assert.doesNotMatch(panel, /from "\.\.\/\.\.\/services/);
  assert.doesNotMatch(panel, /from "\.\.\/services/);
});

test("the conversation i18n keys exist for both locales", () => {
  const zh = read("src/i18n/locales/zh-CN-tasks.ts");
  const en = read("src/i18n/locales/en-US-tasks.ts");
  for (const key of [
    "task.conversation.loading",
    "task.conversation.empty",
    "task.conversation.loadFailed",
    "task.conversation.retry",
    "task.conversation.router",
    "task.message.inputPlaceholder",
    "task.message.send",
    "task.queue.title",
    "task.queue.runNow",
    "task.queue.cancel",
  ]) {
    assert.match(zh, new RegExp(`"${key.replace(".", "\.")}": "`));
    assert.match(en, new RegExp(`"${key.replace(".", "\.")}": "`));
  }
  // 旧 Activity 专属键已删干净。
  assert.doesNotMatch(zh, /"task\.activity\.(?!type\.attention)/);
});
test("task asks follow their originating message, including equal timestamps", () => {
  const at = (i) => `2026-12-23T08:50:0${i}Z`;
  const task = { id: "t", root_id: "r", pending_asks: [
    { id: "gate", source: "action_gate", kind: "approval", action_summary: "finish_worktree", created_at: at(4) },
    { id: "ask", source: "router", kind: "question", questions: [{id:"choice", question:"Which?"}], created_at: at(2) },
  ] };
  const turns = ["start-msg", "router-msg", "later-msg"].map((text,i) => ({
    text, kind: i===1 ? "assistant" : "user", seq:i+1, timestamp:at(i+1),
  }));
  const html = renderToString(React.createElement(I18nProvider,null,
    React.createElement(ConversationMessages,{task,turns,locale:"en"})));
  assert.match(html, /start-msg[\s\S]*router-msg[\s\S]*Which\?[\s\S]*later-msg[\s\S]*finish_worktree/);
  assert.equal(html.match(/data-testid="ask-user-state"/g)?.length,2);
});

test("queued input stays visible without retired task authority prompts", () => {
  const view = (routing) => render(React.createElement(QueuedMessageList, {
    messages: ["a", "b"].map(id => ({ id, body: id, project_routing: routing })),
    locale: "zh-CN", onCancel() {}, onRunNow() {},
  }));
  for (const value of ["handoff_required", "frozen", "expired", "unconfirmed", undefined]) {
    const html = view(value);
    assert.equal((html.match(/data-testid="queued-message"/g) || []).length, 2);
    assert.doesNotMatch(html, /等待项目接管|续期|冻结|Renew the original task|Dispatch is frozen|Message saved/);
  }
});
