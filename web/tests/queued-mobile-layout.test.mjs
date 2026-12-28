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
