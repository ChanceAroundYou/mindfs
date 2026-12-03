import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "vitest";
import { splitConversationActivities } from "../src/shared/activityModel.ts";

// ── S3 安静默认：对话流按可见层级分流 ─────────────────────────────────────
// needs_you（以及存量无 class 行）留在主流；diagnostic 折进「诊断」；
// progress 静默。class 只影响展示，不改活动内容与顺序。
const base = {
  task_id: "task-1",
  author: "system",
  role: "system",
  created_at: "2026-12-03T08:00:00Z",
};

function activity(id, cls) {
  return { ...base, id, type: "attention", class: cls, body: id };
}

test("splitConversationActivities keeps needs_you and legacy rows in the main flow", () => {
  const main = activity("needs", "needs_you");
  const legacy = { ...activity("legacy", undefined), class: undefined };
  const { main: visible, diagnostics } = splitConversationActivities([main, legacy]);

  assert.deepEqual(visible.map((item) => item.id), ["needs", "legacy"]);
  assert.deepEqual(diagnostics, []);
});

test("splitConversationActivities folds diagnostics and drops progress", () => {
  const user = { ...base, id: "user", type: "user_message", author: "user", role: "user", body: "hi" };
  const needs = activity("needs", "needs_you");
  const diag1 = activity("diag-1", "diagnostic");
  const progress = activity("progress", "progress");
  const diag2 = activity("diag-2", "diagnostic");

  const result = splitConversationActivities([user, needs, diag1, progress, diag2]);

  assert.deepEqual(result.main.map((item) => item.id), ["user", "needs"]);
  assert.deepEqual(result.diagnostics.map((item) => item.id), ["diag-1", "diag-2"]);
});

test("ConversationView renders diagnostics as one collapsed section", () => {
  const source = readFileSync(new URL("../src/components/task/ConversationView.tsx", import.meta.url), "utf8");
  assert.match(source, /splitConversationActivities\(activities\)/);
  assert.match(source, /data-testid="task-diagnostics"/);
});