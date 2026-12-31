import { expect, it } from "vitest";
import { mergeExchanges } from "../src/components/task/useProjectWorkspace";
import { projectRows, projectInputLabel } from "../src/components/task/projectChatRows";

const message = { id: "m", seq: 37, body: "check", state: "consumed" };
it("renders a delivery as one assistant row with its own identity and timestamp", () => {
  const delivery = { id: "delivery", seq: 38, kind: "delivery" as const, body: "", answer: "Archived summary", state: "processed", answered_at: "2026-12-31T12:00:00Z" };
  expect(projectRows(delivery, [{id: 1, name: "internal", status: "complete"}])).toEqual([
    { seq: 77, role: "assistant", content: "Archived summary", timestamp: delivery.answered_at },
  ]);
  expect(projectRows({...delivery, answer: ""})).toEqual([]);
});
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

it("keeps project timeline row keys stable when older pages are prepended", () => {
  const older = { id: "older", seq: 12, body: "older prompt", answer: "older answer", state: "processed" };
  const newer = { id: "newer", seq: 37, body: "newer prompt", answer: "newer answer", state: "processed" };
  const calls = [{ id: 4, name: "inspect_task", status: "complete" }];
  const keys = (rows: ReturnType<typeof projectRows>) => rows.map(row => row.seq ?? row.toolCall?.callId);
  const original = [...projectRows(newer, calls)];
  const prepended = [...projectRows(older), ...projectRows(newer, calls)];
  expect(keys(prepended).slice(-original.length)).toEqual(keys(original));
  expect(keys(original)).toEqual([74, "project-newer-4", 75]);
});
it("reports measured input separately when context capacity is unavailable", () => {
  expect(projectInputLabel({token_usage:{inputTokens:311363, outputTokens:719}})).toBe("311K");
  expect(projectInputLabel({context_window:{totalTokens:31,modelContextWindow:4000}, token_usage:{inputTokens:30,outputTokens:1}})).toBe("");
  expect(projectInputLabel(undefined)).toBe("");
});

it("groups consecutive project calls within each message without hiding failures or crossing messages", async () => {
  const { buildTimelineItems, groupConsecutiveToolCalls } = await import("../src/hooks/sessionTimeline");
  const first = Array.from({length: 7}, (_, i) => ({id:i+1,name:i===4 ? "project_request_repair" : "project_inspect",status:i===4 ? "failed" : "complete"}));
  const second = Array.from({length: 5}, (_, i) => ({id:i+20,name:"project_inspect",status:"running"}));
  const rows = [...projectRows(message, first), ...projectRows({...message,id:"other",seq:38},second)];
  const grouped = groupConsecutiveToolCalls(buildTimelineItems(rows as any, {}, {}));
  expect(grouped.map(item => item.type)).toEqual(["user_text", "tool_group", "user_text", "tool_group"]);
  const groups = grouped.filter(item => item.type === "tool_group");
  expect(groups.map(group => group.toolCalls.length)).toEqual([7,5]);
  expect(groups[0].toolCalls[4]).toMatchObject({title:"project_request_repair",status:"failed"});
  expect(groups[1].toolCalls.every(tool => tool.status === "running")).toBe(true);
});
