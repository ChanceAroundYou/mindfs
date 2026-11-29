import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";

// 提问卡的活跃态只认时间线上「仍在 running 且没有答案」的 ask_user 工具调用。
//
// 2026-11-30 用户反馈：ask 明明还卡着，卡片却显示已关闭。取证发现会话行的
// `aux_flags.ask_user_waiting` 会随回合结束 / 新一轮用户消息被清成 false，而
// 工具调用本体仍是 running、没有 answers。用这个会被流程清掉的徽标当卡片判据，
// 就会出现「卡关着、问号灭了、输入锁死」。工具调用自身的 status/answers 才是
// 是否还在等回答的权威事实。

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

test("工具仍 running 时，后到的普通文本不截断活跃提问", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  const timeline = [
    askTool(),
    { type: "user_text", text: "完成了么？需要我做什么？" },
  ];
  assert.equal(
    findActiveAskUserCallId(timeline),
    "call-ask",
    "仍可作答的提问不能被后到的普通文本关掉",
  );
});

test("持久等待标记被清掉但工具仍 running 时，卡片仍保持活跃", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  assert.equal(
    findActiveAskUserCallId([askTool()]),
    "call-ask",
    "回合结束/新一轮会清 aux_flags，但那不代表 ask 已收到答案",
  );
});

test("已收口、已答复、无问题、非 ask 工具都不算活跃", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  assert.equal(findActiveAskUserCallId([askTool({ status: "complete" })]), "");
  assert.equal(findActiveAskUserCallId([askTool({ status: "failed" })]), "");
  assert.equal(findActiveAskUserCallId([askTool({ status: "cancelled" })]), "");
  assert.equal(
    findActiveAskUserCallId([askTool({ meta: { answers: { q_0: "yes" } } })]),
    "",
    "已带答案的 ask 不能再被当成等待中",
  );
  assert.equal(findActiveAskUserCallId([askTool({ questions: [] })]), "");
  assert.equal(findActiveAskUserCallId([askTool({ kind: "bash" })]), "");
});

test("没有 callId 时回退 meta.toolUseId", () => {
  const { findActiveAskUserCallId } = loadAskModule();
  const item = askTool({ callId: undefined, meta: { toolUseId: "toolu-1" } });
  assert.equal(findActiveAskUserCallId([item]), "toolu-1");
});

test("SessionViewer 不再用 aux_flags 或 pending 决定活跃态", () => {
  const viewer = readFileSync(
    new URL("../src/components/session/SessionViewer.tsx", import.meta.url),
    "utf8",
  );
  assert.match(
    viewer,
    /findActiveAskUserCallId\(timeline\)/,
    "只按时间线上的 ask 工具调用判定，不把会被清掉的会话徽标当判据",
  );
  assert.equal(
    viewer.includes("askWaiting"),
    false,
    "aux_flags.ask_user_waiting 会被回合流程清位，不能再驱动卡片",
  );
  assert.equal(
    viewer.includes("findActiveAskUserCallId(timeline, isAwaiting)"),
    false,
    "进程内 pending 会在刷新/重启后丢失，不能再当活跃判据",
  );
});
