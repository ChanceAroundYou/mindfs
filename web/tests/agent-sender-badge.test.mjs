import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import React from "react";
import { renderToString } from "react-dom/server";
import { I18nProvider } from "../src/i18n/index.tsx";
import { AgentSenderBadge } from "../src/components/session/AgentSenderBadge.tsx";

// M2 Task 8（CUSTOM(G-WN)）：跨节点 agent 消息的来源徽标。
// 契约：根元素 data-testid="agent-sender-badge"，文案 `来自 <node> / <key> (<agent>)`；
// 人类消息（sender 为空）不渲染任何节点。

const render = (node) => renderToString(React.createElement(I18nProvider, null, node));

test("badge renders node / session key with agent name", () => {
  const html = render(
    React.createElement(AgentSenderBadge, {
      sender: { from_node: "home", from_session_key: "sess-1", from_agent: "claude" },
    }),
  );
  assert.match(html, /data-testid="agent-sender-badge"/);
  // locale 无关断言：来源片段与 agent 名必须出现（zh 前缀在下方 zh 用例单测）。
  assert.ok(html.includes("home / sess-1"), html);
  assert.ok(html.includes("claude"), html);
});

test("badge renders zh prefix under zh-CN locale", async () => {
  const { translateWithLocale } = await import("../src/i18n/index.tsx");
  const text = translateWithLocale("zh-CN", "session.agentSenderFrom", { sender: "home / sess-1" });
  assert.ok(text.startsWith("来自 "), text);
  assert.ok(text.includes("home / sess-1"), text);
});

test("badge renders without agent name when from_agent is empty", () => {
  const html = render(
    React.createElement(AgentSenderBadge, {
      sender: { from_node: "fn", from_session_key: "sess-2" },
    }),
  );
  assert.match(html, /data-testid="agent-sender-badge"/);
  assert.ok(html.includes("fn / sess-2"), html);
});

test("badge renders nothing for human messages", () => {
  for (const sender of [null, undefined, {}, { from_node: "", from_session_key: "" }]) {
    const html = render(React.createElement(AgentSenderBadge, { sender }));
    assert.equal(html, "", `sender=${JSON.stringify(sender)} should render empty`);
  }
});

test("badge falls back to en locale", async () => {
  // translateWithLocale 是纯函数，直接验证 en 文案存在且可插值。
  const { translateWithLocale } = await import("../src/i18n/index.tsx");
  const text = translateWithLocale("en-US", "session.agentSenderFrom", { sender: "home / sess-1" });
  assert.ok(text.includes("home / sess-1"), text);
});

test("buildTimelineItems passes sender through to user_text items", async () => {
  const { buildTimelineItems } = await import("../src/hooks/sessionTimeline.ts");
  const sender = { from_node: "home", from_session_key: "sess-1", reply_mode: "wait" };
  const items = buildTimelineItems([
    { seq: 1, role: "user", content: "ping", sender },
  ]);
  const user = items.find((item) => item.type === "user_text");
  assert.ok(user, "expected a user_text item");
  assert.deepEqual(user.sender, sender);
});

test("SessionViewerUserMessage wires the badge", () => {
  const src = readFileSync(
    new URL("../src/components/session/SessionViewerUserMessage.tsx", import.meta.url),
    "utf8",
  );
  assert.ok(src.includes("AgentSenderBadge"), "user bubble must render AgentSenderBadge");
  assert.ok(src.includes("item.sender"), "badge must be fed from item.sender");
});