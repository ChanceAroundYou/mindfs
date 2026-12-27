import { expect, it } from "vitest";
import { mergeExchanges } from "../src/components/task/useProjectWorkspace";
import { projectRows, projectInputLabel } from "../src/components/task/projectChatRows";

const message = { id: "m", seq: 37, body: "check", state: "consumed" };
it("keeps timeline identity on polling and updates the same tool before the answer", () => {
  const old = [message];
  expect(mergeExchanges(old, [{ ...message }])).toBe(old);
  const calls = [{ id: 1, name: "inspect_task", status: "running" }];
  const rows = projectRows(message, calls);
  expect(rows.map(r => r.role)).toEqual(["user","tool"]);
  const done = projectRows({ ...message, state:"processed", answer:"done" },[{...calls[0],status:"complete"}]);
  expect(done.map(r=>r.role)).toEqual(["user","tool","assistant"]);
  expect(done[1].toolCall?.callId).toBe(rows[1].toolCall?.callId);
  expect(done[2].seq).toBe(75);
  expect(projectRows({...message,state:"unverified"},calls)).toEqual([]);
});
it("reports measured input separately when context capacity is unavailable", () => {
  expect(projectInputLabel({token_usage:{inputTokens:311363, outputTokens:719}})).toBe("311K");
  expect(projectInputLabel({context_window:{totalTokens:31,modelContextWindow:4000}, token_usage:{inputTokens:30,outputTokens:1}})).toBe("");
  expect(projectInputLabel(undefined)).toBe("");
});
