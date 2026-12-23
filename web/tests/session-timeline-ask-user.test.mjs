import assert from "node:assert/strict";
import { test } from "vitest";
import { dedupeToolCards } from "../src/hooks/sessionTimeline.ts";

test("dedupeToolCards merges ask question metadata and answer status", () => {
  const initial = { id: "ask", type: "tool", toolCall: { callId: "call-1", kind: "ask_user", status: "running", meta: { questions: [{ question: "继续？", options: [{ label: "是" }] }] } } };
  const update = { id: "update", type: "tool", toolCall: { callId: "call-1", kind: "ask_user", status: "complete", meta: { answers: { q_0: "是" } } } };
  const [merged] = dedupeToolCards([initial, update]);
  assert.equal(merged.id, "ask");
  assert.equal(merged.toolCall.status, "complete");
  assert.equal(merged.toolCall.meta.questions[0].options[0].label, "是");
  assert.equal(merged.toolCall.meta.answers.q_0, "是");
});
