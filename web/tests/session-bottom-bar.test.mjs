import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

// 2026-11-28 用户要求重做会话尾部（G-SK）：
//   1. 控件只留复制 / fork / 时间，agent 图标移除；
//   2. 每条已完成消息各自保留控件行，不聚合；
//   3. 消息流最后一行：左侧 运行中 > 子代理 > 最新轮控件（互斥），右侧状态栏；随流滚动；
//   4. 底部关联文件面板彻底移除，只留左侧栏入口；
//   5. 最后一行与历史控件行共用同一个行骨架，上边距也走同一算法，只有右槽不同。
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

const { findLatestCompletedTurnIndex, selectSessionTail } = await import(
  "../src/components/session/sessionViewerFormat.ts"
);
const { hasSessionWaitingIndicator } = await import(
  "../src/components/session/SessionViewerWaitingIndicator.tsx"
);

const turn = (turnKey, completed) => ({
  id: turnKey,
  type: "assistant_text",
  content: turnKey,
  turnMeta: { turnKey, completed, content: turnKey, seq: 1 },
});

test("底部控件槽只认最新一个已完整结束的轮次", () => {
  const items = [
    turn("s1", true),
    { id: "u", type: "user_text", content: "下一问" },
    turn("s2", true),
    { id: "transient-thought", type: "thought", content: "运行中" },
    turn("s3", false),
  ];
  assert.equal(findLatestCompletedTurnIndex(items), 2);
  assert.equal(findLatestCompletedTurnIndex([]), -1);
  assert.equal(findLatestCompletedTurnIndex([turn("s9", false)]), -1);
});

test("尾行只看最后一项：刚发出即停止时不再沿用上一条 assistant 的负边距", () => {
  const completed = turn("s7", true);
  const user = { id: "u", type: "user_text", content: "新问题" };

  // 正常收尾：已完成轮就在最后一项，控件提到尾行；assistant_text 的段落负边距仍是 -10px。
  assert.deepEqual(selectSessionTail([user, completed]), {
    actionsIndex: 1,
    skipActionsIndex: 1,
    marginTop: "-10px",
  });

  // 刚发出就停止：最后一项是 user_text，上一条 assistant 已完成但已是历史轮。
  // 尾行间距必须按 user_text 取 10px，控件下标为 -1（历史轮控件留在原位）。
  assert.deepEqual(selectSessionTail([completed, user]), {
    actionsIndex: -1,
    skipActionsIndex: -1,
    marginTop: "10px",
  });

  // 运行中的新轮：尾行由等待提示接管，不能把上一条已完成轮的控件搬到尾行。
  const running = turn("s8", false);
  assert.deepEqual(selectSessionTail([completed, running]), {
    actionsIndex: -1,
    skipActionsIndex: -1,
    marginTop: "-10px",
  });

  // 等待提示只占尾行，不能让已完成回复失去原位控件。
  for (const items of [[completed, user], [completed, running], [user, completed]]) {
    assert.deepEqual(selectSessionTail(items, true), {
      actionsIndex: -1,
      skipActionsIndex: -1,
      marginTop: items.at(-1) === completed ? "0" : items.at(-1) === user ? "10px" : "-10px",
    });
  }

  // 卡片收尾的已完成轮：控件可接管，间距与正文的视觉间距一致（10px）。
  const tool = { ...turn("s9", true), type: "tool" };
  assert.deepEqual(selectSessionTail([user, tool]), {
    actionsIndex: 1,
    skipActionsIndex: 1,
    marginTop: "10px",
  });

  assert.deepEqual(selectSessionTail([]), {
    actionsIndex: -1,
    skipActionsIndex: -1,
    marginTop: "0",
  });
});

test("没有可接管的尾轮时只渲染状态条，不搬历史轮控件", async () => {
  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { SessionViewerTurnActionsSlot } = await import(
    "../src/components/session/SessionViewerTurnActionsSlot.tsx"
  );
  const { SessionViewerStatusBar } = await import(
    "../src/components/session/SessionViewerStatusBar.tsx"
  );
  const html = renderToString(
    React.createElement(SessionViewerTurnActionsSlot, {
      timeline: [],
      turnIndex: -1,
      marginTop: "4px",
      timelineItemMeta: [],
      locale: "zh-CN",
      copiedMessageKeys: {},
      copyResetTimersRef: { current: {} },
      setCopiedMessageKeys: () => {},
      t: (key) => key,
      themeColor: "#000",
      userMetaButtonStyle: {},
      right: React.createElement(SessionViewerStatusBar, {
        exchanges: [{ role: "agent", agent: "claude" }],
        agents: [],
        themeColor: "#000",
      }),
    }),
  );
  assert.match(html, /data-testid="session-bottom-bar"/, "尾行容器仍在");
  assert.match(html, /data-testid="session-status-bar"/, "状态条仍常驻");
  assert.doesNotMatch(html, /data-testid="turn-actions"/, "没有尾轮时不能搬历史轮控件");
  assert.match(html, /margin-top:4px/, "间距按最后一项传入");
});

test("等待提示三档共用同一判据，运行中优先于子代理", () => {
  const base = { isAwaiting: false, isStreaming: false };
  assert.equal(hasSessionWaitingIndicator(base), false);
  assert.equal(hasSessionWaitingIndicator({ ...base, isStreaming: true }), true);
  assert.equal(hasSessionWaitingIndicator({ ...base, isAwaiting: true }), true);
  assert.equal(hasSessionWaitingIndicator({ ...base, isDelegating: true }), true);
  assert.equal(hasSessionWaitingIndicator({ ...base, isAwaitingAnswer: true }), true);
  // 指示器内部把「空心档」压到自跑之下：delegating/awaiting 只在既未等待也未流式时成立。
  const indicator = read("src/components/session/SessionViewerWaitingIndicator.tsx");
  assert.match(
    indicator,
    /const delegating = !isAwaiting && !isStreaming && !!isDelegating;/,
    "running 必须压过 subagent",
  );
  assert.match(
    indicator,
    /const awaitingAnswer = !isAwaiting && !isStreaming && !!isAwaitingAnswer;/,
    "running 必须压过 awaiting-answer",
  );
});

test("尾行与历史控件行共用行骨架，等待只接管尾行左槽，状态条只在尾行", () => {
  const viewer = read("src/components/session/SessionViewer.tsx");
  assert.match(
    viewer,
    /\{showTailRow \? \(\s*showWaiting \? \(\s*<SessionViewerActionRow/,
    "运行中/子代理走等待提示行",
  );
  assert.match(
    viewer,
    /const showTailRow = !\(loading && !hasVisibleTimeline\)/,
    "首屏骨架阶段不渲染任何尾行状态",
  );
  assert.match(viewer, /\{showTailRow \? \(/, "尾行整体受首屏加载门禁");
  assert.match(
    viewer,
    /\) : \(\s*<SessionViewerTurnActionsSlot/,
    "只有空闲分支才渲染最新轮控件",
  );
  assert.match(viewer, /<SessionViewerWaitingIndicator/, "等待分支渲染等待提示");
  assert.match(viewer, /<SessionViewerTurnActionsSlot/, "空闲分支渲染最新轮控件");
  assert.match(viewer, /const tailStatus = \(/, "运行与空闲共用同一个状态条");
  assert.match(viewer, /right=\{tailStatus\}/, "状态条在尾行右侧");
  assert.match(
    viewer,
    /skipActionsAtIndex=\{tailSkipIndex\}/,
    "仅跳过尾行实际接管的轮次",
  );
  assert.match(
    viewer,
    /selectSessionTail\(timeline, showWaiting\)/,
    "尾轮、跳过项与间距由同一选择器算出",
  );
  assert.match(viewer, /const tailSkipIndex = tail\.skipActionsIndex/, "时间线与尾行使用同一个控件下标");
  assert.match(viewer, /const tailMarginTop = tail\.marginTop/, "尾行间距只看最后一项");
  assert.doesNotMatch(
    viewer,
    /turnFooterMarginTop\(tailItem\)/,
    "删掉「按最新完成轮算间距」的第二套逻辑",
  );

  const row = read("src/components/session/SessionViewerActionRow.tsx");
  assert.match(row, /data-testid=\{testId\}/);
  assert.match(row, /marginBottom: "4px"/, "上下间距由统一骨架控制");
  assert.match(row, /marginLeft: "auto"/, "右槽靠右");
  assert.doesNotMatch(
    row,
    /minHeight|padding|position: "sticky"|position: "fixed"/,
    "不再有尾行专属的高度、内边距或悬浮定位",
  );
  assert.equal(
    fs.existsSync(path.join(root, "src/components/session/SessionViewerBottomBar.tsx")),
    false,
    "尾行专属包装已删除，不保留第二套样式",
  );

  const slot = read("src/components/session/SessionViewerTurnActionsSlot.tsx");
  assert.match(slot, /marginTop=\{marginTop\}/, "尾行上边距使用调用方统一结果");
  assert.match(slot, /right=\{right\}/, "右槽只在最后一轮传入");
  const status = read("src/components/session/SessionViewerStatusBar.tsx");
  assert.match(status, /justifyContent: "flex-end"/, "状态栏居右");
  assert.match(status, /flexWrap: "nowrap"/, "状态栏自身不换行、不挤到下一行");
  assert.match(status, /minHeight: "16px"/, "状态条与轮次控件行等高");
  assert.doesNotMatch(status, /position: "sticky"|position: "fixed"/, "状态栏不固定");
});

test("每条已完成轮自有控件行；只留复制 / fork / 时间，右槽只给最后一行", () => {
  const actions = read("src/components/session/SessionViewerTurnActions.tsx");
  assert.doesNotMatch(actions, /AgentIcon/, "agent 图标已移除");
  assert.match(actions, /session\.copyMarkdown/);
  assert.match(actions, /session\.forkFromMessage/);
  assert.match(actions, /data-testid="turn-meta-time"/);
  assert.match(actions, /<SessionViewerActionRow/, "控件行统一走左右骨架");
  assert.doesNotMatch(actions, /alignSelf/, "不再靠 alignSelf 单独调位置");
  const timeline = read("src/components/session/SessionViewerTimeline.tsx");
  assert.match(timeline, /lastIndexByTurn\.get\(turnMeta\.turnKey\) === idx/, "每轮在收尾位置画控件");
  assert.match(timeline, /idx !== skipActionsAtIndex/, "仅跳过已由尾行展示的操作");
  assert.match(timeline, /<SessionViewerTurnActions/, "时间线内保留历史轮控件");
  assert.doesNotMatch(timeline, /<SessionViewerStatusBar/, "历史轮右侧没有状态条");
  const slot = read("src/components/session/SessionViewerTurnActionsSlot.tsx");
  assert.match(slot, /turnIndex: number/, "尾轮下标由 selectSessionTail 传入");
  assert.match(slot, /marginTop: string/, "间距由调用方按最后一项传入");
  assert.match(slot, /marginTop=\{marginTop\}/, "尾行上边距直接使用统一结果");
  assert.doesNotMatch(slot, /findLatestCompletedTurnIndex/, "槽内不再自行推断最新完成轮");
  assert.match(slot, /testId="session-bottom-bar"/, "没有尾轮时仍渲染状态条行");
});

test("尾行所有左右间距至少 4px、同字号、不换行", () => {
  const row = read("src/components/session/SessionViewerActionRow.tsx");
  assert.match(row, /flexWrap: "nowrap"/);
  assert.match(row, /gap: "4px"/, "左右槽之间最小 4px");
  assert.match(row, /overflow: "hidden"/, "左右槽都不允许画到对方区域造成遮挡");
  assert.match(row, /flexShrink: 1/, "右槽可收缩，宽模型名不挤占左侧控件");
  assert.match(
    row,
    /flex: "0 0 auto"/,
    "左槽不收缩：窄屏下先省略右侧状态，不能裁掉复制/fork/时间控件",
  );
  assert.match(row, /flexShrink: 0/, "左槽显式不收缩");

  const actions = read("src/components/session/SessionViewerTurnActions.tsx");
  assert.equal(
    (actions.match(/gap: "4px"/g) || []).length,
    2,
    "按钮组内部、按钮与时间之间都至少 4px",
  );
  assert.match(actions, /fontSize: "10px"/);
  assert.match(actions, /whiteSpace: "nowrap"/, "时间标签不得换行");
  assert.doesNotMatch(actions, /gap: "(2|3)px"/, "不得残留更小的内部间距");

  const waiting = read("src/components/session/SessionViewerWaitingIndicator.tsx");
  assert.match(waiting, /gap: "4px"/);
  assert.match(waiting, /fontSize: "10px"/, "等待提示与控件同字号");

  const status = read("src/components/session/SessionViewerStatusBar.tsx");
  assert.equal(
    (status.match(/gap: "4px"/g) || []).length,
    2,
    "图标与模型、模型与上下文之间都至少 4px",
  );
  assert.match(status, /fontSize: "10px"/, "状态条与控件同字号");
  assert.match(status, /flexWrap: "nowrap"/);
  assert.doesNotMatch(
    status,
    /gap: "(2|3|8|10|12)px"|fontSize: "12px"/,
    "尾行不得残留更小或旧的大间距、大字号",
  );
  assert.match(status, /chooseStatusTier/, "按实际可用宽度选择降级档位");
  assert.match(status, /ResizeObserver/, "宽度变化时要重新量，不能只在首次渲染决定");
  assert.match(status, /data-tier=\{tier\}/, "档位要挂到 DOM 上便于验证");

  const badge = read("src/components/session/SessionViewerTokenViews.tsx");
  assert.match(badge, /flexWrap: "nowrap"/, "上下文徽标不得折行");
  assert.doesNotMatch(
    badge,
    /fontWeight:|letterSpacing:/,
    "徽标不得靠加粗或字距显示成另一种字号",
  );
  assert.doesNotMatch(badge, /&middot;used/, "·used 已去掉");
});

test("状态条按整数 K 展示用量，百分比按原始值计算", async () => {
  const { formatContextWindowLabel } = await import(
    "../src/components/session/SessionViewerTokenViews.tsx"
  );
  const context = { totalTokens: 92_500, modelContextWindow: 258_400 };
  assert.equal(formatContextWindowLabel(context), "36%(93/258K)");
  assert.equal(formatContextWindowLabel(context, false), "93/258K");
  const label = (modelContextWindow, totalTokens = 200_000) =>
    formatContextWindowLabel({ totalTokens, modelContextWindow }, false);
  assert.equal(label(258_400, 121_000), "121/258K");
  assert.equal(label(258_400, 230), "<1/258K");
  assert.equal(label(1_000_000), "200K/1M");
  assert.equal(label(1_048_576), "200K/1M");
  assert.equal(label(1_050_000), "200K/1M");
  assert.equal(label(1_050_001), "200K/1.1M");
  assert.equal(label(1_150_001), "200K/1.2M");
  assert.equal(label(2_000_000, 1_100_000), "1.1M/2M");
  const screenshot = { totalTokens: 228_400, modelContextWindow: 1_048_576 };
  assert.equal(formatContextWindowLabel(screenshot, false), "228K/1M");
  assert.equal(formatContextWindowLabel({ ...screenshot, totalTokens: 230 }, false), "<1K/1M");
  assert.equal(formatContextWindowLabel({ totalTokens: 230, modelContextWindow: 900 }, false), "230/900");
});

test("尾行每段文本共用 16px 行框，绿色上下文左右留白", () => {
  // 之前只有左侧时间有 minHeight:16px；右侧三段文字是 line-height:normal 的
  // 11px 行框，靠父级居中才勉强落在同一行。括号、回收图标的字形上下伸不一，
  // 视觉上就参差不齐。统一行框高度后再让父级 align-items:center 对齐。
  const files = [
    "src/components/session/SessionViewerActionRow.tsx",
    "src/components/session/SessionViewerTurnActions.tsx",
    "src/components/session/SessionViewerWaitingIndicator.tsx",
    "src/components/session/SessionViewerStatusBar.tsx",
    "src/components/session/SessionViewerTokenViews.tsx",
  ];
  for (const file of files) {
    assert.match(
      read(file),
      /lineHeight: "16px"/,
      `${file} 里的文字必须用同一个 16px 行框`,
    );
  }
  const badge = read("src/components/session/SessionViewerTokenViews.tsx");
  // 行骨架 gap 4px 已生效，但徽标 6px 内边距把文字间可见留白撑到 10px；
  // 2px 内边距保留徽标两侧留白，同时把可见间隔压回 6px。
  assert.match(badge, /padding: "0 2px"/, "绿色上下文两侧留白压到 2px");
});

test("底部关联文件面板彻底移除，只剩左侧栏入口", () => {
  const viewer = read("src/components/session/SessionViewer.tsx");
  assert.doesNotMatch(viewer, /SessionViewerRelatedFiles/);
  assert.doesNotMatch(viewer, /useRelatedFiles/);
  assert.equal(
    fs.existsSync(path.join(root, "src/components/session/SessionViewerRelatedFiles.tsx")),
    false,
  );
  assert.equal(
    fs.existsSync(path.join(root, "src/components/session/useRelatedFiles.ts")),
    false,
  );
  // 左侧栏入口（文件树 related 页签）仍在。
  const tabs = read("src/components/file/FileTreeProjectTabs.tsx");
  assert.match(tabs, /fileTree\.relatedFiles/);
});

test("尾行左侧等待文案最多 7 个字，过长流状态也要截断", async () => {
  const { zhCNSessions } = await import("../src/i18n/locales/zh-CN-sessions.ts");
  for (const key of [
    "session.generating",
    "session.sentWaiting",
    "session.subagentRunning",
    "session.awaitingAnswer",
    "session.recovering",
  ]) {
    assert.ok(
      Array.from(zhCNSessions[key]).length <= 7,
      `${key} 现在是「${zhCNSessions[key]}」，超过 7 个字`,
    );
  }
  assert.equal(zhCNSessions["session.sentWaiting"], "等待响应");
  const indicator = await import("../src/components/session/SessionViewerWaitingIndicator.tsx");
  assert.equal(indicator.shortenWaitingText("已发送，等待响应..."), "已发送，等待…");
  assert.equal(indicator.shortenWaitingText("生成中"), "生成中");
});

test("等待、流式和回复完成之间切换，每轮只有一组复制和 Fork", async () => {
  const { createElement: h } = await import("react");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { SessionViewerTimeline } = await import("../src/components/session/SessionViewerTimeline");
  const { SessionViewerTurnActionsSlot } = await import("../src/components/session/SessionViewerTurnActionsSlot");
  const { I18nProvider } = await import("../src/i18n/index.tsx");
  const reply = turn("s1", true);
  const next = turn("s2", true);
  next.turnMeta.seq = 2;
  for (const [timeline, waiting, expected] of [
    [[reply], false, 1], [[reply], true, 1],
    [[reply, { id: "u", type: "user_text", content: "下一问" }], true, 1],
    [[reply, turn("pending", false)], true, 1],
    [[reply, next], false, 2], [[turn("pending", false)], true, 0],
  ]) {
    const props = {
      timeline, timelineItemMeta: timeline.map(() => ({ userIndex: 0 })), t: key => key,
      copiedMessageKeys: {}, savedPromptKeys: {}, onForkAgentMessage() {}, locale: "zh-CN",
      copyResetTimersRef: { current: {} }, onFileClickRef: { current: null },
      themeColor: "#000", userMetaButtonStyle: {},
    };
    const tail = selectSessionTail(timeline, waiting);
    const html = renderToStaticMarkup(h(I18nProvider, null, h(SessionViewerTimeline, { ...props, skipActionsAtIndex: tail.skipActionsIndex })))
      + (waiting ? "" : renderToStaticMarkup(h(SessionViewerTurnActionsSlot, { ...props, turnIndex: tail.actionsIndex })));
    for (const action of ["copyMarkdown", "forkFromMessage"]) {
      assert.equal(html.split('aria-label="session.' + action + '"').length - 1, expected, action);
    }
  }
});

test("项目对话复用普通状态文案，正常投递阶段不再单独显示", async () => {
  const { renderToStaticMarkup } = await import("react-dom/server");
  const React = (await import("react")).default;
  const { SessionViewerWaitingIndicator } = await import("../src/components/session/SessionViewerWaitingIndicator.tsx");
  const { zhCNSessions } = await import("../src/i18n/locales/zh-CN-sessions.ts");
  const render = (props) => renderToStaticMarkup(React.createElement(SessionViewerWaitingIndicator, {
    isAwaiting: true, isStreaming: false, t: key => zhCNSessions[key], ...props,
  }));
  assert.match(render({ sending: true }), /发送中/);
  assert.match(render({}), /等待响应/);
  assert.match(render({ activity: { kind: "tool" } }), /执行工具中/);
  assert.match(render({ activity: { kind: "generating" } }), /生成中/);
  assert.match(render({ isAwaiting: false, isAwaitingAnswer: true }), /等待你回答/);
  assert.equal(render({ isAwaiting: false }), "");
  const workspace = read("src/components/task/ProjectWorkspace.tsx");
  assert.doesNotMatch(workspace, /waitingLabel|pr-feedback|pr\.(msg\.(received|consumed)|sending|waiting|pending)\b/);
  assert.match(workspace, /inputLabel: input/);
  assert.match(read("src/components/session/SessionViewer.tsx"), /fallbackInput=\{externalHistory\?\.inputLabel\}/);
});
