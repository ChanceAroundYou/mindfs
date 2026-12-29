import { describe, expect, it } from "vitest";
import { finishSessionTimeline, dedupeToolCards, groupConsecutiveToolCalls, settleRunningTools } from "../src/hooks/sessionTimeline";
import type { TimelineItem, TurnMeta } from "../src/hooks/sessionBlocks";
const meta: TurnMeta = { turnKey: "s1", completed: true, content: "" };
function tool(id: string, status: string, turnMeta = meta): TimelineItem {
  return { id, type: "tool", toolTurnId: "turn", turnMeta, toolCall: { callId: id, kind: "read", status } };
}
describe("tool reconciliation", () => {
  it("merges before grouping and does not invent success for ended calls", () => {
    const calls = [tool("a", "running"), tool("b", "running"), tool("c", "running"), tool("d", "running"), tool("e", "running"), tool("a", "failed")];
    const result = groupConsecutiveToolCalls(settleRunningTools(dedupeToolCards(calls)));
    expect(result).toHaveLength(1);
    expect(result[0].type).toBe("tool_group");
    if (result[0].type !== "tool_group") return;
    expect(result[0].toolCalls.map(c => c.status)).toEqual(["failed", "unknown", "unknown", "unknown", "unknown"]);
  });
  it("merges duplicate updates before locating an appended message and grouping", () => {
    const user: TimelineItem = { id: "user", type: "user_text", content: "hi", seq: 1 };
    const calls = [tool("a", "running"), tool("b", "complete"), tool("c", "complete"), tool("d", "complete"), tool("e", "complete"), tool("a", "failed")];
    const rows = [{ seq: 1, role: "user", mindfs_id: "turn" }];
    const blocks = { "1": [{ seq: 1, pos: 1, type: "steer", text: "more", mindfs_id: "turn", steer_queue_id: "q", steer_status: "confirmed" as const, steer_anchor_tool: "a" }] };
    const result = finishSessionTimeline([user, ...calls], rows, blocks);
    expect(result.map(item => item.id)).toEqual(["user", "a", "steer:1:turn:q", "b", "c", "d", "e"]);
    expect(result[1].type === "tool" && result[1].toolCall.status).toBe("failed");
  });
  it("preserves active calls and distinct turn identities", () => {
    const active = { ...meta, turnKey: "s2", completed: false };
    const a = tool("same", "running", active);
    const b = { ...tool("same", "complete"), toolTurnId: "another" } as TimelineItem;
    const result = settleRunningTools(dedupeToolCards([a, b]));
    expect(result).toHaveLength(2);
    expect(result[0].type === "tool" && result[0].toolCall.status).toBe("running");
  });
});
