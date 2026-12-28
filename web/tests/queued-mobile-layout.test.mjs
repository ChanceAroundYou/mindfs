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
