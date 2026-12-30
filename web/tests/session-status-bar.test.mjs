import assert from "node:assert/strict";
import { test } from "vitest";

const { selectSessionStatus } = await import("../src/shared/sessionStatus.ts");
const { chooseStatusTier } = await import(
  "../src/components/session/SessionViewerStatusBar.tsx"
);

// 会话底部常驻状态条：模型 / 上下文 / 缓存命中。
//
// 2026-11-28 用户要求：运行中也显示、实时更新、永不消失；各 harness 上报字段不同，
// 缺哪项就隐藏哪项，不能显示伪造的 0。
test("状态取最新 agent 行，运行中的瞬时行也算", () => {
  const status = selectSessionStatus([
    { role: "user", content: "问题" },
    {
      role: "agent",
      agent: "claude",
      model: "claude-opus-5-5",
      model_display_name: "Opus 5.5",
      effort: "high",
      context_window: { totalTokens: 200_000, modelContextWindow: 1_000_000 },
      token_usage: { inputTokens: 100, outputTokens: 20, cacheReadTokens: 90 },
    },
    { role: "agent", agent: "claude", model: "claude-sonnet-5", model_display_name: "Sonnet 5" },
  ]);
  assert.equal(status.agent, "claude");
  assert.equal(status.model.model, "claude-sonnet-5", "模型取最近一次有值的行（运行中实时前进）");
  assert.equal(status.model.modelDisplayName, "Sonnet 5");
  assert.deepEqual(
    status.contextWindow,
    { totalTokens: 200_000, modelContextWindow: 1_000_000 },
    "新回合还没回填统计时，上一轮的值继续显示（不闪空）",
  );
  assert.equal(status.tokenUsage.cacheReadTokens, 90);
});

test("会话级实时元信息兜底；全缺时每个字段都为空但状态对象仍存在", () => {
  const fromSession = selectSessionStatus([], {
    agent: "codex",
    model: "gpt-5",
    context_window: { totalTokens: 10, modelContextWindow: 200 },
  });
  assert.equal(fromSession.agent, "codex");
  assert.equal(fromSession.model.model, "gpt-5");
  assert.deepEqual(fromSession.contextWindow, { totalTokens: 10, modelContextWindow: 200 });

  const empty = selectSessionStatus(undefined, undefined);
  assert.equal(empty.agent, undefined);
  assert.equal(empty.contextWindow, undefined);
  assert.equal(empty.tokenUsage, undefined);
});

test("上下文窗口只有一半数据时不渲染（不伪造）", () => {
  const status = selectSessionStatus([
    { role: "agent", context_window: { totalTokens: 0, modelContextWindow: 200_000 } },
  ]);
  assert.equal(status.contextWindow, undefined);
});

test("尾行文案紧凑：模型·effort、上下文无 ·used、同为 K 时只标一次单位", async () => {
  const { formatModelMeta } = await import(
    "../src/components/session/sessionViewerFormat.ts"
  );
  assert.equal(formatModelMeta({ modelDisplayName: "ok", effort: "max" }), "ok·max");
  assert.equal(
    formatModelMeta({ modelDisplayName: "ok", effort: "max", fastService: "on" }),
    "ok·max·fast",
    "fast 与 effort 同样不加空格",
  );

  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import(
    "../src/components/session/SessionViewerStatusBar.tsx"
  );
  const html = renderToString(
    React.createElement(SessionViewerStatusBar, {
      exchanges: [
        {
          role: "agent",
          agent: "claude",
          model: "ok",
          model_display_name: "ok",
          effort: "max",
          context_window: { totalTokens: 92_500, modelContextWindow: 200_000 },
          token_usage: { inputTokens: 100, outputTokens: 10, cacheReadTokens: 96 },
        },
      ],
      agents: [],
      themeColor: "#000",
    }),
  );
  assert.match(html, /ok·max/);
  // 去掉 SSR 的注释分隔符和标签，断言用户真正看到的连续文案。
  const visible = html.replace(/<!--.*?-->/g, "").replace(/<[^>]+>/g, "");
  assert.match(visible, /46%\(93\/200K\)/, "共用尾部的 K");
  assert.doesNotMatch(html, /(&middot;|·)used/, "·used 已去掉");
  assert.match(html, /♻ 96%/);
});

test("状态条按可用宽度逐级降级：先隐藏上下文百分比，再压缓存", async () => {
  const widths = {
    model: 100,
    contextFull: 120,
    contextCounts: 50,
    cacheFull: 40,
    cacheIcon: 12,
  };
  assert.equal(chooseStatusTier(300, widths), 0);
  assert.equal(chooseStatusTier(300, widths, 340), 1, "手机即便勉强放得下，也保留一点空白");
  assert.equal(chooseStatusTier(300, widths, 800), 0, "宽屏保留百分比");
  assert.equal(chooseStatusTier(250, widths), 1, "先隐藏百分比，保留 100/200K 用量");
  assert.equal(chooseStatusTier(175, widths), 2, "还不够就把缓存压成 ♻");
  assert.equal(chooseStatusTier(130, widths), 3, "再不够才隐藏上下文");
  assert.equal(chooseStatusTier(100, widths), 4, "最后只留模型");
  assert.equal(chooseStatusTier(60, widths), 4, "模型自己再靠 overflow 省略");

  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { ContextWindowBadge, CacheHitBadge } = await import(
    "../src/components/session/SessionViewerTokenViews.tsx"
  );
  const visible = (html) => html.replace(/<!--.*?-->/g, "").replace(/<[^>]+>/g, "");
  const context = renderToString(
    React.createElement(ContextWindowBadge, {
      contextWindow: { totalTokens: 100_000, modelContextWindow: 200_000 },
    }),
  );
  assert.match(visible(context), /50%\(100\/200K\)/);
  const contextCompact = renderToString(
    React.createElement(ContextWindowBadge, {
      contextWindow: { totalTokens: 100_000, modelContextWindow: 200_000 },
      showDetail: false,
    }),
  );
  assert.equal(visible(contextCompact), "100/200K", "窄屏先隐藏百分比，保留用量计数");
  assert.doesNotMatch(visible(contextCompact), /%|\(|\)/, "压缩态不带百分比，也不留括号");
  const cache = renderToString(
    React.createElement(CacheHitBadge, {
      usage: { inputTokens: 100, outputTokens: 10, cacheReadTokens: 80 },
    }),
  );
  assert.equal(visible(cache), "♻ 80%");
  const cacheCompact = renderToString(
    React.createElement(CacheHitBadge, {
      usage: { inputTokens: 100, outputTokens: 10, cacheReadTokens: 80 },
      showPercent: false,
    }),
  );
  assert.equal(visible(cacheCompact), "♻");
});

test("状态条容器常驻，字段按 harness 上报情况逐项显示", async () => {
  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import(
    "../src/components/session/SessionViewerStatusBar.tsx"
  );
  const render = (exchanges) =>
    renderToString(
      React.createElement(SessionViewerStatusBar, {
        exchanges,
        session: { agent: "claude" },
        agents: [],
        themeColor: "#000",
      }),
    );

  const full = render([
    {
      role: "agent",
      agent: "claude",
      model: "claude-opus-5-5",
      context_window: { totalTokens: 100_000, modelContextWindow: 200_000 },
      token_usage: { inputTokens: 100, outputTokens: 10, cacheReadTokens: 80 },
    },
  ]);
  assert.match(full, /data-testid="session-status-bar"/);
  assert.match(full, /data-testid="status-model"/);
  assert.match(full, /data-testid="status-context"/);
  assert.match(full, /data-testid="status-cache"/);

  const bare = render([{ role: "agent", agent: "claude" }]);
  assert.match(bare, /data-testid="session-status-bar"/, "没有统计时容器也不消失");
  assert.doesNotMatch(bare, /data-testid="status-context"/);
  assert.doesNotMatch(bare, /data-testid="status-cache"/, "harness 没上报缓存就不能画 0%");

  const idle = render([]);
  assert.match(idle, /data-testid="session-status-bar"/, "空会话加载期状态条位置稳定");
});


test("项目上轮输入和已知上下文共用状态行，已知上下文优先", async () => {
  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import("../src/components/session/SessionViewerStatusBar.tsx");
  const make = (window) => renderToString(React.createElement(SessionViewerStatusBar, {
    exchanges: [{ role: "agent", agent: "codex", context_window: window }],
    themeColor: "#000", fallbackInput: "上轮输入 333K",
  }));
  assert.match(make(undefined), /上轮输入 333K/);
  const actual = make({ totalTokens: 17000, modelContextWindow: 258000 });
  assert.doesNotMatch(actual, /上轮输入/);
  assert.match(actual, /17\/258K/);
});

test("drawer 项目消息结果显示在常驻状态条，移动端可点开说明", async () => {
  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { SessionViewerStatusBar } = await import("../src/components/session/SessionViewerStatusBar.tsx");
  const notice = "Request outcome unconfirmed. Check before continuing.";
  const html = renderToString(React.createElement(SessionViewerStatusBar, {
    exchanges: [], themeColor: "#000", statusNotice: notice,
  }));
  assert.match(html, /data-testid="status-uncertain"/);
  const target = html.match(/popovertarget="([^"]+)"/i)?.[1];
  assert.ok(target && html.includes('id="' + target + '"'));
  assert.match(html, /popover="auto"/);
  assert.match(html, /title="Request outcome unconfirmed\. Check before continuing\."/);
  assert.match(html, /var\(--status-warn\)/);
});
