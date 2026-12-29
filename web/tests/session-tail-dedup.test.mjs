import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { test } from "vitest";

// 2026-11-27 CMAI 实测：尾部同一段 598 字思考块出现两次，且模型/用量统计行消失。
// 持久数据（blocks / exchange jsonl）里没有重复，重复只来自两条前端来源：
//   1) 窗口与缓存各持一份不同对象的同一 seq —— composedExchanges 只按对象同一性去重；
//   2) 已落定的 thinking 由 blocks 渲染（带 turnMeta），流式残留的 seq=0 thought 行
//      内容一字不差却没有 turnMeta —— overlay 只在 mindfs_id 相同时按身份对账。
// 这里钉住内容兜底与回合边界判据。

function loadModule(sourcePath, stubs) {
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require(specifier) {
      if (stubs && stubs[specifier]) return stubs[specifier];
      throw new Error(`Unexpected module import: ${specifier}`);
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

const realBlocks = await import("../src/hooks/sessionBlocks.ts");

const timeline = loadModule(path.resolve(import.meta.dirname, "../src/hooks/sessionTimeline.ts"), {
  "./sessionSteerProjection": { projectSteerTimeline: (items) => items },
  "./sessionAssistantTimeline": { buildAssistantTimeline: () => [] },
  "./stableTimelineID": { stableTimelineID: () => "stable" },
  "./sessionBlocks": {
    blocksForSeq: (blocks, seq) => blocks?.[String(seq)],
    blocksTailMessageText: realBlocks.blocksTailMessageText,
    blocksTextContent: () => "",
    buildAssistantTimelineFromBlocks: () => [],
    isBlankText: () => false,
    isPlaceholderThought: () => false,
    normalizeToolCall: (value) => value,
  },
});

const format = loadModule(
  path.resolve(import.meta.dirname, "../src/components/session/sessionViewerFormat.ts"),
  {},
);

test("duplicate transient thought is dropped once the same content is persisted", () => {
  const meta = { seq: 237 };
  const items = [
    { id: "block:237:45", type: "thought", content: "同一段 598 字思考", turnMeta: meta },
    { id: "block:237:46", type: "assistant_text", content: "结论", turnMeta: meta },
    { id: "transient-thought", type: "thought", content: "  同一段 598 字思考\n" },
  ];
  const out = timeline.dropDuplicatedTransientThoughts(items);
  assert.deepEqual(out.map((item) => item.id), ["block:237:45", "block:237:46"]);
});

test("a genuinely new transient thought is kept", () => {
  const items = [
    { id: "block:237:45", type: "thought", content: "上一轮思考", turnMeta: { seq: 237 } },
    { id: "transient-thought", type: "thought", content: "这一轮刚流出来的思考" },
  ];
  const out = timeline.dropDuplicatedTransientThoughts(items);
  assert.deepEqual(out.map((item) => item.id), ["block:237:45", "transient-thought"]);
});

test("completed turns own exactly one control-row position, even with a trailing transient row", () => {
  const turn237 = { seq: 237, turnKey: "s237", completed: true };
  const turn239 = { seq: 239, turnKey: "s239", completed: true };
  const running = { seq: 0, turnKey: "t30", completed: false };
  const text = { id: "block:237:46", type: "assistant_text", content: "结论", turnMeta: turn237 };
  const sameTurn = { id: "block:237:47", type: "tool", toolCall: {}, turnMeta: turn237 };
  const nextTurn = { id: "block:239:0", type: "assistant_text", content: "下一轮", turnMeta: turn239 };
  const runningText = { id: "t30:0", type: "assistant_text", content: "运行中", turnMeta: running };
  const transient = { id: "transient-thought", type: "thought", content: "下一轮" };
  const user = { id: "u", type: "user_text", content: "下一问" };
  const items = [text, sameTurn, user, nextTurn, transient, runningText];

  const ends = format.collectCompletedTurnEndIndices(items);
  assert.equal(ends.size, 2, "只有已完成的持久轮次拥有控件行位置");
  assert.equal(ends.get("s237"), 1, "同一轮的最后一行才是收尾");
  assert.equal(ends.get("s239"), 3);
  assert.equal(ends.has("t30"), false, "运行中的瞬时轮次不得出现控件");
  assert.equal(format.collectCompletedTurnEndIndices([text, transient]).get("s237"), 0,
    "尾部瞬时行不改变上一轮的收尾位置");
});
// 落盘行与 seq=0 的瞬时行在流式期间同时存在：正文一份来自块流、一份来自原始 chunk
// 拼接，尾行归属在两者之间摆动。落盘后必须按 mindfs_id 丢掉同一轮的瞬时尾巴；
// 但块流/正文都还没到时要保留，否则正文会瞬间消失。
test("persisted turn drops its own transient tail by mindfs_id", () => {
  const persisted = [{ seq: 154, mindfs_id: "turn-a", content: "" }];
  const transient = [
    { seq: 0, mindfs_id: "turn-a", content: "同一轮正文" },
    { seq: 0, mindfs_id: "turn-b", content: "下一轮正文" },
  ];
  const blocks = { "154": [{ seq: 154, pos: 0, type: "text", text: "同一轮正文" }] };
  const kept = timeline.dropPersistedTurnTails(transient, persisted, blocks);
  assert.deepEqual(kept.map((item) => item.mindfs_id), ["turn-b"]);
});

test("transient tail survives until the persisted turn is renderable", () => {
  const persisted = [{ seq: 154, mindfs_id: "turn-a", content: "" }];
  const transient = [{ seq: 0, mindfs_id: "turn-a", content: "仍在流式" }];
  const kept = timeline.dropPersistedTurnTails(transient, persisted, {});
  assert.equal(kept, transient, "块流未到时不能丢掉瞬时行");
  const withText = timeline.dropPersistedTurnTails(
    transient,
    [{ seq: 154, mindfs_id: "turn-a", content: "完整正文" }],
    {},
  );
  assert.equal(withText.length, 0, "落盘行自带正文即可接管");
});

// 内容兜底需要尾行本身就是 agent 行：没有 role 的持久行不参与比较，
// 否则任何同文本的瞬时行都会被误判成重放。
test("content fallback requires the persisted tail row to be an agent row", () => {
  const persisted = [{ seq: 154, mindfs_id: "turn-a", content: "正文" }];
  const transient = [{ seq: 0, content: "正文" }];
  assert.equal(timeline.dropPersistedTurnTails(transient, persisted, {}), transient);
});

// 2026-11-29 线上实测：一轮的 user 行与 agent 行共用同一个 mindfs_id。user 行在发送时
// 就已落盘（正文放在块流里），若把它也算成「这一轮可渲染」，流式第一帧就会把 agent
// 瞬时行丢掉 —— 表现为整轮没有流式，直到中断/完成落盘时才一次性刷出全部正文。
test("the persisted user row of the same turn does not count as the agent body being persisted", () => {
  const persisted = [{ seq: 13, role: "user", mindfs_id: "turn-a", content: "" }];
  const transient = [{ seq: 0, role: "agent", mindfs_id: "turn-a", content: "正在流式输出的正文" }];
  const blocks = { "13": [{ seq: 13, pos: 0, type: "text", text: "用户这一轮的问题" }] };
  assert.equal(
    timeline.dropPersistedTurnTails(transient, persisted, blocks),
    transient,
    "user 行落盘不代表 agent 正文已落盘，瞬时行必须保留",
  );
  // WS 的 session.user_message 回包给 user 行带的是完整正文（磁盘行才留空），
  // 在线路径因此走的是 hasText 分支而不是块流分支。
  const liveUserRow = [{ seq: 13, role: "user", mindfs_id: "turn-a", content: "用户这一轮的问题" }];
  assert.equal(
    timeline.dropPersistedTurnTails(transient, liveUserRow, {}),
    transient,
    "user 行自带正文同样不算 agent 正文已落盘",
  );
  const withAgentRow = timeline.dropPersistedTurnTails(
    transient,
    [
      ...persisted,
      { seq: 13, role: "agent", mindfs_id: "turn-a", content: "" },
    ],
    blocks,
  );
  assert.equal(withAgentRow.length, 0, "同一轮的 agent 行落盘且可渲染后才接管");
});

// 2026-11-29 线上（会话 1795879978-cda55daba6d8）：打开会话时尾部同一条回答出现两次。
// 服务端在挂载时重放尚未清空的 `session.stream`（reset:true），里面是**已落盘**那一轮的
// message_chunk，事件不带 mindfs_id。前端按 seq=0 瞬时 agent 行接住，按身份永远对不上，
// 于是块流里已经画过的最后一条正文又整段出现了一次（918 字思考块之后紧跟 410 字正文）。
// 尾行判据：只认「seq 最大的持久行且它是 agent 行」的最后一条正文 —— 工具调用之后的
// text 块原样拼接，不插空行、不含工具调用之前的中间正文。
test("identity-less replay of the persisted tail message is dropped by content", () => {
  const tail = "任务分组头左侧图标不再随鼠标悬停放大，提交：a9843837。";
  const persisted = [
    { seq: 33, role: "user", mindfs_id: "turn-34", content: "" },
    { seq: 34, role: "agent", mindfs_id: "turn-34", content: "" },
  ];
  const blocks = {
    "34": [
      { seq: 34, pos: 54, type: "text", text: "中间进度说明" },
      { seq: 34, pos: 93, type: "tool_call", toolcall: { callId: "c1" } },
      { seq: 34, pos: 94, type: "text", text: "已改为固定宽态：" },
      { seq: 34, pos: 95, type: "reasoning", text: "思考".repeat(300) },
      { seq: 34, pos: 96, type: "text", text: tail },
    ],
  };
  // 重放行没有 mindfs_id、没有 turnMeta 之外的任何身份。
  const transient = [{ seq: 0, role: "agent", content: `已改为固定宽态：${tail}` }];
  assert.deepEqual(
    timeline.dropPersistedTurnTails(transient, persisted, blocks),
    [],
    "重放的已落盘正文必须丢掉，否则块流之外会再画一遍",
  );
  // 负例：还在流式输出（前缀）或混进了中间正文 —— 不是同一条完整回答，不能丢。
  const partial = [{ seq: 0, role: "agent", content: "已改为固定宽态：" }];
  assert.equal(
    timeline.dropPersistedTurnTails(partial, persisted, blocks),
    partial,
    "流式中的前缀不得被当成重放"
  );
  const withIntermediate = [
    { seq: 0, role: "agent", content: `中间进度说明已改为固定宽态：${tail}` },
  ];
  assert.equal(
    timeline.dropPersistedTurnTails(withIntermediate, persisted, blocks),
    withIntermediate,
    "尾行只取最后一个工具调用之后的正文",
  );
  // 非 agent 瞬时行（工具卡等）不受内容判据影响。
  const toolRow = [{ seq: 0, role: "tool", content: `已改为固定宽态：${tail}` }];
  assert.equal(timeline.dropPersistedTurnTails(toolRow, persisted, blocks), toolRow);
});

// 新一轮已经开始时，上一轮的重放文本不能把正在输出的新回答误删。
// 判据只看 seq 最大的持久行：它一变成 user 行，就不再做内容比较。
test("a newer persisted user row disables content-based tail dropping", () => {
  const tail = "上一轮的回答";
  const persisted = [
    { seq: 34, role: "agent", mindfs_id: "turn-34", content: tail },
    { seq: 35, role: "user", mindfs_id: "turn-35", content: "" },
  ];
  const transient = [{ seq: 0, role: "agent", content: tail }];
  assert.equal(
    timeline.dropPersistedTurnTails(transient, persisted, {}),
    transient,
    "最新持久行是 user 行时不得按内容丢瞬时行",
  );
});

// 没有块流的旧格式持久行同样按 content 兜底；有块流时以块流为准。
test("content fallback uses persisted content when no blocks are stored", () => {
  const persisted = [{ seq: 34, role: "agent", content: "旧格式正文" }];
  const transient = [{ seq: 0, role: "agent", content: "  旧格式正文\n" }];
  assert.deepEqual(timeline.dropPersistedTurnTails(transient, persisted, {}), []);
});
