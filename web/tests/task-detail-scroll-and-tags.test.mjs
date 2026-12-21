import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { ConversationMessages } from "../src/components/task/ConversationView.tsx";
import {
  SCROLL_CONVERGE_MAX_FRAMES,
  SCROLL_CONVERGE_MIN_FRAMES,
  SCROLL_CONVERGE_STABLE_FRAMES,
  STICK_REARM_PX,
  distanceFromBottom,
} from "../src/components/common/scrollToBottom.ts";

// 任务详情两件事：回到底部复用会话那一颗、胶囊换正式 icon、移动端与桌面一致。
// 类型胶囊随 Activity 消息流一起退役（S9）：对话流现在是 Router 会话转录，
// 用户/Router 两侧由气泡方向区分，不再给每条消息打类型标签。

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");

const turn = (seq, kind, text) => ({ seq, kind, text });

const render = (turns, props = {}) =>
  renderToString(
    React.createElement(
      I18nProvider,
      { initialLocale: "zh-CN" },
      React.createElement(ConversationMessages, { turns, locale: "zh-CN", ...props }),
    ),
  );

// ── 对话流形态：用户/Router 转录，不再有类型胶囊 ────────────────────────

test("转录按 seq 渲染用户与 Router 两侧，没有类型胶囊", () => {
  const html = render([
    turn(1, "user", "帮我看看这个 bug"),
    turn(2, "assistant", "已经定位到原因了"),
  ]);
  assert.match(html, /data-testid="transcript-message-user"/);
  assert.match(html, /data-testid="transcript-message-assistant"/);
  assert.match(html, /帮我看看这个 bug/);
  assert.match(html, /已经定位到原因了/);
  assert.doesNotMatch(html, /activity-type-tag/);
  assert.doesNotMatch(html, /activity-status/);
});

test("空转录显示「暂无对话」，加载与错误态各自有 testid", () => {
  assert.match(render([]), /data-testid="conversation-empty"/);
  assert.match(render([], { loading: true }), /data-testid="conversation-loading"/);
  assert.match(render([], { error: "boom", onReload() {} }), /data-testid="conversation-error"/);
});

// ── 回到底部：同一个按钮、同一套收敛 ───────────────────────────────────

test("回到底部按钮由会话与任务详情共用同一个组件", () => {
  const button = read("../src/components/common/ScrollToBottomButton.tsx");
  const sessionControls = read("../src/components/session/SessionViewerFloatingControls.tsx");
  const conversation = read("../src/components/task/ConversationView.tsx");

  // 组件自身保留会话浮层的外观与无障碍名称。
  assert.match(button, /export function ScrollToBottomButton/);
  assert.match(button, /aria-label=\{label\}/);
  assert.match(button, /width: "34px"/);
  assert.match(button, /height: "34px"/);

  assert.match(sessionControls, /import \{ ScrollToBottomButton \} from "\.\.\/common\/ScrollToBottomButton"/);
  assert.match(sessionControls, /<ScrollToBottomButton/);
  assert.match(conversation, /import \{ ScrollToBottomButton \} from "\.\.\/common\/ScrollToBottomButton"/);
  assert.match(conversation, /testId="conversation-jump-latest"/);
  // 任务详情不许自己再造一套滚动：不得直接滚 window。
  assert.doesNotMatch(conversation, /window\.scrollTo|scrollIntoView/);
});

test("显隐阈值与逐帧收敛与会话共用同一份实现", () => {
  const shared = read("../src/components/common/scrollToBottom.ts");
  const hook = read("../src/components/task/useConversationJumpToLatest.ts");
  const sessionScroll = read("../src/components/session/useSessionViewerScroll.ts");

  assert.equal(STICK_REARM_PX, 2);
  assert.equal(SCROLL_CONVERGE_MIN_FRAMES, 8);
  assert.equal(SCROLL_CONVERGE_STABLE_FRAMES, 3);
  assert.equal(SCROLL_CONVERGE_MAX_FRAMES, 120);
  assert.match(shared, /export function convergeScrollToBottom/);
  // distanceFromBottom 与收敛写的是同一个 maxTop 口径。
  assert.match(shared, /scrollHeight - el\.clientHeight - el\.scrollTop/);

  assert.match(hook, /from "\.\.\/common\/scrollToBottom"/);
  // 显隐阈值任务侧单独一档（输入框在滚动流里），但仍用共享的 distanceFromBottom 口径。
  assert.match(hook, /export const JUMP_VISIBLE_PX = 200;/);
  assert.match(hook, /distanceFromBottom\(scroller\) > JUMP_VISIBLE_PX/);
  // Layout growth can change bottom distance without dispatching scroll.
  assert.match(hook, /new ResizeObserver\(update\)/);
  assert.match(hook, /resizeObserver\.observe\(anchor\.parentElement \?\? scroller\)/);
  assert.match(hook, /resizeObserver\.observe\(scroller\)/);
  assert.match(hook, /resizeObserver\.disconnect\(\)/);
  // 刚打开、刚自动落底时不该亮着：底部内边距/收尾区只有几十像素。
  assert.ok(200 > 46, "阈值必须高于面板底部收尾区，否则打开即显示");
  assert.match(hook, /convergeScrollToBottom\(scroller\)/);
  // 用户上滚/键盘上翻立刻让位，不和手势抢位置。
  assert.match(hook, /event\.deltaY < 0/);

  assert.match(sessionScroll, /convergeScrollToBottom\(container/);
  // 会话侧不重复实现帧循环。
  assert.doesNotMatch(sessionScroll, /requestAnimationFrame\(step\)/);
});

test("任务详情的滚动容器是面板正文，不另开滚动区", () => {
  const hook = read("../src/components/task/useConversationJumpToLatest.ts");
  const scroll = read("../src/components/task/conversationScroll.ts");
  assert.match(hook, /findScrollContainer\(anchor\)/);
  assert.match(scroll, /export function findScrollContainer/);
  // 只看 overflowY，不看当前内容高度：短内容时也要先把带滚动监听的容器找到。
  assert.match(scroll, /if \(style\.overflowY === "auto" \|\| style\.overflowY === "scroll"\) return node;/);
  // 移动端与桌面共用同一个入口：按钮不得按视口宽度条件渲染。
  const conversation = read("../src/components/task/ConversationView.tsx");
  assert.doesNotMatch(conversation, /isMobile|matchMedia|max-width/);
});

// ── 胶囊的展开/收起改用人字箭头 icon ───────────────────────────────────

test("两个胶囊使用 SVG 箭头，不再用 ▸/▾ 字符", () => {
  const entries = read("../src/components/task/TaskInspectEntries.tsx");
  const icon = read("../src/components/common/ChevronIcon.tsx");
  assert.match(entries, /import \{ ChevronIcon \} from "\.\.\/common\/ChevronIcon"/);
  assert.match(entries, /<ChevronIcon open=\{open\} \/>/);
  assert.doesNotMatch(entries, /▸|▾/);
  // 状态仍由按钮自己的 aria-expanded 表达，图形只是装饰。
  assert.match(entries, /aria-expanded=\{open\}/);
  assert.match(icon, /aria-hidden="true"/);
  assert.match(icon, /rotate\(90deg\)/);
  // 展开互斥不变。
  assert.match(entries, /setOpenSection\(\(current\) => \(current === section \? null : section\)\)/);
});

test("distanceFromBottom 到底时为 0", () => {
  assert.equal(
    distanceFromBottom({ scrollHeight: 1000, clientHeight: 600, scrollTop: 400 }),
    0,
  );
  assert.equal(
    distanceFromBottom({ scrollHeight: 1000, clientHeight: 600, scrollTop: 100 }),
    300,
  );
  // 内容不足一屏时不产生负数。
  assert.equal(distanceFromBottom({ scrollHeight: 300, clientHeight: 600, scrollTop: 0 }), 0);
});
