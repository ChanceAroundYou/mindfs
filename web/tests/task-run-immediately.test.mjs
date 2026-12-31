import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import React from "react";
import { renderToString } from "react-dom/server";
import { test } from "vitest";
import { I18nProvider } from "../src/i18n/index.tsx";
import { TaskMessageInput } from "../src/components/task/TaskMessageInput.tsx";
import { QueuedMessageList } from "../src/components/task/QueuedMessageList.tsx";
import { RunImmediatelyControl } from "../src/components/task/RunImmediatelyControl.tsx";

// 「立即执行」的两个落点（S9 队列模型）：
//  - 新建任务面板：输入框右下角控件行里的纯图标方形开关，外观与发送键同一套
//    （composerSendButtonStyle 的 panel 形态），旁边是「选择工作流」。勾掉时
//    建完任务的首条留言排队，勾上时立刻派发。
//  - 任务详情面板：发送框里不再有它；「立即执行」是排队留言列表头部的派发按钮，
//    打 POST /api/tasks/{id}/run-now，派发最早一条排队留言给 Router。
// 这里钉源码契约与组件输出，几何由 Playwright 实测。

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");
const render = (node) => renderToString(React.createElement(I18nProvider, null, node));
const inputProps = {
  body: "",
  onBodyChange: () => {},
  rootId: "/tmp/project",
  choice: "empty",
  versionId: "",
  onWorkflowChange: () => {},
  sending: false,
  onSend: () => {},
};

test("开关只有一种形态：纯图标方形，与发送键共用 composerSendButtonStyle", () => {
  const control = read("../src/components/task/RunImmediatelyControl.tsx");

  // 不再有 toggle/action 两态，也没有另一套胶囊外观。
  assert.doesNotMatch(control, /mode: "toggle" \| "action"/);
  assert.doesNotMatch(control, /function pillStyle/);
  assert.doesNotMatch(control, /data-testid="run-immediately-action"/);

  // 外观直接取自发送键那套：panel 形态 + 主题色，禁用时同一函数的灰底。
  assert.match(control, /composerSendButtonStyle\(\{/);
  assert.match(control, /variant: "panel"/);
  assert.match(control, /enabled: active && !disabled/);

  // 仍是真实 checkbox（读屏与键盘拿到的还是开关），只是文字被藏起来。
  assert.match(control, /<input[\s\S]{0,200}?type="checkbox"[\s\S]{0,200}?checked=\{active\}/);
  assert.match(control, /const label = t\("task\.startImmediately"\)/);
  assert.match(control, /aria-label=\{label\}/);
  assert.match(control, /const hint = t\("task\.startImmediatelyHint"\)/);
  assert.match(control, /title=\{hint\}/);
  assert.match(control, /data-testid="run-immediately-toggle"/);
  // 图标而不是文字。
  assert.match(control, /<RunNowIcon \/>/);
  assert.doesNotMatch(control, />\s*\{label\}\s*</, "按钮里不再渲染文字标签");
});

test("新建面板：开关 + 选择工作流同在控件行，详情输入框只有选择工作流", () => {
  const panel = read("../src/components/app/TaskInlineEditPanel.tsx");
  const input = read("../src/components/task/TaskMessageInput.tsx");

  assert.match(panel, /extraControls=\{\(\n\s+<TaskComposerControls/);
  assert.match(panel, /<RunImmediatelyControl[\s\S]{0,300}?active=\{taskInlineEdit\.startImmediately\}/);
  assert.match(panel, /onToggle=\{\(next\) => setTaskInlineEdit/);
  assert.match(panel, /<TaskComposerControls[\s\S]{0,1800}?choice=\{taskInlineEdit\.workflowChoice\}/);
  assert.match(panel, /extraControlsExtraInset=\{128 \+ \(agents\.length > 0 \? 34 : 0\)\}/);
  // 名字那一行只剩输入框：旧的内联 checkbox 已删。
  assert.doesNotMatch(panel, /type="checkbox"/);

  // 详情面板：发送框不带「立即执行」（派发入口在排队列表上），但有 Agent 选择器 + 选择工作流。
  // 控件组与普通会话同形：绝对定位在右下角、与文本同一行，不是独立控件行。
  assert.doesNotMatch(input, /RunImmediatelyControl/);
  assert.match(input, /<TaskComposerControls/);
  const controls = read("../src/components/task/TaskComposerControls.tsx");
  assert.match(controls, /<AgentSelector/);
  assert.match(controls, /<WorkflowSelector/);
  assert.doesNotMatch(input, /controlRowBelow/);
  assert.match(input, /extraControlsExtraInset=\{agents && agents\.length > 0 \? 34 : 0\}/);
});

test("排队留言的派发入口在队列列表头部，不在发送框", () => {
  const view = read("../src/components/task/ConversationView.tsx");
  const queue = read("../src/components/task/QueuedMessageList.tsx");
  const input = read("../src/components/task/TaskMessageInput.tsx");

  // 队列头部：计数标题 + 派发按钮（runningNow 时禁用并换文案）。
  assert.match(queue, /data-testid="task-queue-run-now"/);
  assert.match(queue, /disabled=\{runningNow\}/);
  assert.match(queue, /runningNow \? t\("task\.queue\.runningNow"\) : t\("task\.queue\.runNow"\)/);

  // 连接层把队列 hook 的 runNow 接下去；取消逐条走 DELETE。
  assert.match(view, /onRunNow=\{handleRunNow\}/);
  assert.match(view, /onCancel=\{handleCancelQueued\}/);
  assert.match(queue, /onCancel\(message\)/);
  assert.doesNotMatch(input, /onRunNow|run-now/);
});

test("组件输出：开关是方形图标键，排队列表按有无留言决定是否出现", () => {
  const off = render(React.createElement(RunImmediatelyControl, { active: false, onToggle: () => {} }));
  const on = render(React.createElement(RunImmediatelyControl, { active: true, onToggle: () => {} }));
  for (const html of [off, on]) {
    assert.match(html, /data-testid="run-immediately-toggle"/);
    // 与发送键同一套几何：28×28、圆角 8px、方形。
    assert.match(html, /width:28px;height:28px;border-radius:8px/);
    assert.doesNotMatch(html, /立即执行<\/|建完任务就/, "按钮里没有可见文字");
  }
  assert.match(on, /type="checkbox"[^>]*checked/);
  assert.doesNotMatch(off, /type="checkbox"[^>]*checked/);
  // 开启态实心 accent 底，关闭态是同一函数的灰底（不是另一套样式）。
  assert.match(on, /background:var\(--accent-color\)/);
  assert.match(off, /background:rgba\(100, 116, 139, 0\.22\)/);

  // 详情输入框：只有工作流选择器，没有派发按钮。
  const without = render(React.createElement(TaskMessageInput, inputProps));
  assert.match(without, /data-testid="task-advanced-controls"/);
  assert.match(without, /aria-expanded="false"/);
  assert.doesNotMatch(without, /task-queue-run-now|run-immediately/);

  // 排队列表：有留言才有按钮与取消键；派发中禁用。
  const queuedMessage = {
    id: "m1",
    task_id: "task-1",
    root_id: "root-1",
    body: "hi",
    state: "queued",
    created_at: "2026-12-19T00:00:00Z",
  };
  const list = render(
    React.createElement(QueuedMessageList, {
      messages: [queuedMessage],
      cancellingId: null,
      runningNow: false,
      locale: "zh-CN",
      onCancel: () => {},
      onRunNow: () => {},
    }),
  );
  assert.match(list, /data-testid="task-queue-run-now"/);
  assert.match(list, /data-testid="queued-message-cancel"/);
  const dispatching = render(
    React.createElement(QueuedMessageList, {
      messages: [queuedMessage],
      cancellingId: null,
      runningNow: true,
      locale: "zh-CN",
      onCancel: () => {},
      onRunNow: () => {},
    }),
  );
  assert.match(dispatching, /data-testid="task-queue-run-now"[^>]*disabled/);
  const cancelling = render(
    React.createElement(QueuedMessageList, {
      messages: [queuedMessage],
      cancellingId: "m1",
      runningNow: false,
      locale: "zh-CN",
      onCancel: () => {},
      onRunNow: () => {},
    }),
  );
  assert.match(cancelling, /data-testid="queued-message-cancel"[^>]*disabled/);
});

test("RunNow 复用任务控制面：派发最早一条排队留言", () => {
  const hook = read("../src/hooks/useTaskMessageQueue.ts");
  // 队列就是后端统一留言队列（GET /messages），取消只删未消费的（DELETE）。
  assert.match(hook, /listTaskMessages\(taskId, rootId, nodeId\)/);
  assert.match(hook, /cancelTaskMessage\(taskId, rootId, message\.id, nodeId\)/);
  assert.match(hook, /runTaskNow\(rootId, taskId, nodeId\)/, "run-now reuses the task control plane");
  assert.match(hook, /dispatches the earliest queued message|最早一条/i);
});

test("两种语言都有开关与派发文案", () => {
  const zh = read("../src/i18n/locales/zh-CN-tasks.ts");
  const en = read("../src/i18n/locales/en-US-tasks.ts");
  for (const src of [zh, en]) {
    assert.match(src, /"task\.startImmediately": "/);
    assert.match(src, /"task\.startImmediatelyHint": "/);
    assert.match(src, /"task\.startingNow": "/);
    assert.match(src, /"task\.queue\.runNow": "/);
    assert.match(src, /"task\.queue\.runningNow": "/);
    assert.match(src, /"task\.queue\.cancel": "/);
  }
  assert.match(zh, /"task\.startImmediatelyHint": "建完任务就立刻派发首条留言"/);
});