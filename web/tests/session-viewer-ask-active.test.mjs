import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";

// 提问卡活跃态与列表问号徽标必须同源。
//
// 原实现把 active 绑在 `session.pending`（StreamHub 的进程内状态）上，还用时间线里
// 最后一条文本截断扫描：服务一重启 / 页面一刷新，pending 就没了，但会话行的
// `aux_flags.ask_user_waiting` 仍亮着 —— 列表显示「有 ask」，打开会话却是 Closed、
// 输入框锁死、提交按钮不可用（2026-11-29 用户反馈）。
//
// 修法：判据只认持久化的 `aux_flags.ask_user_waiting`（列表徽标同源），扫描只按
// tool_call 自身的 status/questions 找最新未答的一问，不再被后到的普通文本截断。

function loadAskModule() {
  const source = readFileSync(
    new URL("../src/components/session/sessionViewerAskUser.ts", import.meta.url),
    "utf8",
  );
  const compiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require: (id) => {
      if (String(id).includes("AskUserQuestionCard")) {
        return { getAskUserQuestions: (toolCall) => toolCall?.questions || [] };
      }
      return {};
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: "sessionViewerAskUser.ts" });
  return sandbox.exports;
}

function askTool(overrides = {}) {
  return {
    type: "tool",
    toolCall: {
      kind: "ask_user",
      status: "running",
      callId: "call-ask",
      questions: [{ question: "允许安装 Rust 工具链吗？", options: [] }],
      ...overrides,
    },
  };
}

test("持久等待标记为真时，后到的普通文本不截断活跃提问", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  const timeline = [
    askTool(),
    { type: "user_text", text: "完成了么？需要我做什么？" },
  ];
  assert.equal(
    findActiveAskUserCallId(timeline, true),
    "call-ask",
    "列表问号还亮着，提问卡就必须仍可作答；时间线尾部的用户文本不能把它关掉",
  );
});

test("持久等待标记为假时，哪怕工具仍 running 也不给活跃态", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  assert.equal(
    findActiveAskUserCallId([askTool()], false),
    "",
    "提交答案 / 新一轮用户消息会把持久标记清掉，卡片必须随之关闭",
  );
});

test("已收口、无问题、非 ask 工具都不算活跃", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  assert.equal(findActiveAskUserCallId([askTool({ status: "complete" })], true), "");
  assert.equal(findActiveAskUserCallId([askTool({ questions: [] })], true), "");
  assert.equal(findActiveAskUserCallId([askTool({ kind: "bash" })], true), "");
  assert.equal(
    findActiveAskUserCallId([askTool({ status: "cancelled" })], true),
    "",
  );
});

test("没有 callId 时回退 meta.toolUseId", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  const item = askTool({ callId: undefined, meta: { toolUseId: "toolu-1" } });
  assert.equal(findActiveAskUserCallId([item], true), "toolu-1");
});

test("SessionViewer 用会话行的 aux_flags 驱动，不再用进程内 pending", () => {
  const viewer = readFileSync(
    new URL("../src/components/session/SessionViewer.tsx", import.meta.url),
    "utf8",
  );
  assert.match(
    viewer,
    /const askWaiting = !!session\?\.aux_flags\?\.ask_user_waiting;/,
    "活跃判据必须与列表问号徽标同源（持久化的 aux_flags）",
  );
  assert.match(
    viewer,
    /findActiveAskUserCallId\(timeline, askWaiting\)/,
    "把持久标记传给活跃扫描",
  );
  assert.equal(
    viewer.includes("findActiveAskUserCallId(timeline, isAwaiting)"),
    false,
    "进程内 pending 会在刷新/重启后丢失，不能再当活跃判据",
  );
});