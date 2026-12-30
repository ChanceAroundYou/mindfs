import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { test } from "vitest";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const read = (rel) => readFileSync(join(root, rel), "utf8");
const list = read("src/components/action/QueuedMessagesList.tsx");
const fixture = read("tests/fixtures/chat-steer.tsx");

test("mobile queued content wraps above a separate action row while desktop stays inline", () => {
  assert.match(list, /gridTemplateColumns: isMobile \? "minmax\(0, 1fr\)" : "minmax\(0, 1fr\) auto"/);
  assert.match(list, /whiteSpace: isMobile \|\| \["sent", "unknown", "record_failed"\].*\? "pre-wrap" : "nowrap"/);
  assert.match(list, /overflowWrap: isMobile \|\| .*\? "anywhere" : undefined/);
  assert.match(list, /data-testid="queued-message-content"/);
  assert.match(list, /data-testid="queued-message-actions"/);
  assert.match(fixture, /"VeryLongUnbrokenQueuedMessage"\.repeat\(8\)/);
});

test("queued rows keep their height, only the first item carries steer, and edit guards IME Enter", () => {
  assert.match(list, /flex:\s*"0 0 auto"/);
  assert.match(list, /onCompositionStart=/);
  assert.match(list, /onCompositionEnd=/);
  assert.match(list, /nativeEvent\.isComposing/);
  assert.match(list, /nativeEvent\.keyCode === 229/);
  assert.match(fixture, /id="many"/);
  assert.match(fixture, /index === 0 \? \{ steer_token: "first-token" \}/);
});

test("failed queue edits keep the editor open for retry", () => {
  const hook = read("src/components/action/useQueuedMessagesList.ts");
  assert.match(hook, /try\s*\{\s*await onUpdate\(queueId, nextText\);\s*\}\s*catch/);
  assert.ok(hook.indexOf("catch") < hook.indexOf("setEditingQueueId(null)", hook.indexOf("const saveEdit")));
  assert.match(fixture, /failUpdate/);
});

test("排队说明只出现在操作区的感叹号中，兼容 AGY 的正式名称与简写", async () => {
  const { default: React } = await import("react");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { I18nProvider } = await import("../src/i18n/index.tsx");
  const { QueuedMessagesList } = await import("../src/components/action/QueuedMessagesList.tsx");
  const render = (item, sessionAgent) => renderToStaticMarkup(React.createElement(I18nProvider, null,
    React.createElement(QueuedMessagesList, { sessionAgent, queuedMessages: [{ id: "q", content: "用户正文", ...item }] })));
  for (const html of [render({ agent: "antigravity" }), render({ agent: "AGY" }), render({}, "antigravity")]) {
    assert.match(html, /data-testid="queued-message-content"[^>]*>用户正文<\/div>/);
    assert.match(html, /queued-message-actions.*queued-message-hint.*AGY.*popover="auto"/);
  }
  const submitted = render({ agent: "antigravity", steer_mode: "agy_prompt", steer_state: "sent" });
  assert.match(submitted, /Added to this turn/);
  assert.doesNotMatch(submitted, /AGY/);
  assert.doesNotMatch(submitted, /Claude|queued-message-steer/);
  assert.doesNotMatch(render({ steer_token: "ok" }), /queued-message-hint/);
  for (const steer_state of ["sending", "unknown", "sent", "record_failed", "rejected"]) {
    assert.match(render({ steer_state }), /queued-message-hint/);
  }
  const rejected = render({ agent: "antigravity", steer_mode: "agy_prompt", steer_state: "rejected" });
  assert.match(rejected, /aria-label="Edit queued message"/);
  assert.doesNotMatch(rejected.match(/<button[^>]*aria-label="Edit queued message"[^>]*>/)?.[0] || "", /disabled/);
  assert.match(rejected, /queued-message-hint/);
});
