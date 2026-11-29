import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";
import { buildTimelineItems } from "../src/hooks/sessionTimeline.ts";
import { buildTimelineItemMeta } from "../src/components/session/buildTimelineItemMeta.ts";

const root = resolve(fileURLToPath(import.meta.url), "../..");
const read = (path) => readFileSync(resolve(root, path), "utf8");

const emptyTurn = (seq, timestamp = "2026-11-29T06:33:00Z") => ({
  seq,
  role: "user",
  content: "",
  timestamp,
});

test("persisted blank user turns become stable empty_turn items", () => {
  const items = buildTimelineItems([
    emptyTurn(86, "2026-11-29T06:00:00Z"),
    emptyTurn(172),
  ]);
  const placeholders = items.filter((item) => item.type === "empty_turn");
  assert.equal(placeholders.length, 2);
  assert.deepEqual(
    placeholders.map((item) => item.seq),
    [86, 172],
  );
  assert.ok(placeholders.every((item) => item.reason === "no_content"));
  assert.match(placeholders[0].id, /s86/);
  assert.match(placeholders[1].id, /s172/);

  const prepended = buildTimelineItems([
    { seq: 1, role: "user", content: "earlier", timestamp: "2026-11-29T05:00:00Z" },
    emptyTurn(86, "2026-11-29T06:00:00Z"),
    emptyTurn(172),
  ]);
  const after = prepended.filter((item) => item.type === "empty_turn");
  assert.deepEqual(after.map((item) => item.id), placeholders.map((item) => item.id));
});

test("transient blank user rows remain skipped", () => {
  const items = buildTimelineItems([{ seq: 0, role: "user", content: "" }]);
  assert.equal(items.filter((item) => item.type === "empty_turn").length, 0);
});

test("empty_turn is not counted as a user message", () => {
  const items = buildTimelineItems([
    { seq: 85, role: "user", content: "real message", timestamp: "2026-11-29T05:59:00Z" },
    emptyTurn(86, "2026-11-29T06:00:00Z"),
  ]);
  const metas = buildTimelineItemMeta(items);
  const placeholderIndex = items.findIndex((item) => item.type === "empty_turn");
  assert.ok(placeholderIndex >= 0);
  assert.equal(metas[placeholderIndex].userIndex, 0);
});

test("placeholder rendering and copy are wired", () => {
  const timeline = read("src/components/session/SessionViewerTimeline.tsx");
  assert.match(timeline, /item\.type === "empty_turn"/);
  assert.match(timeline, /data-session-seq=\{item\.seq\}/);
  assert.match(timeline, /t\("session\.emptyTurnNoContent"\)/);
  assert.match(read("src/i18n/locales/zh-CN-sessions.ts"), /"session\.emptyTurnNoContent": "此轮没有可显示的正文"/);
  assert.match(read("src/i18n/locales/en-US-sessions.ts"), /"session\.emptyTurnNoContent": "This turn has no visible content"/);
  assert.match(read("src/components/session/useUserMessageSummaries.ts"), /item\.type === "user_text"/);
});
