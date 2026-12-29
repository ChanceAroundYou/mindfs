import { describe, expect, it } from "vitest";
import { projectSteerTimeline } from "../src/hooks/sessionSteerProjection";
import type { TimelineItem } from "../src/hooks/sessionBlocks";
const user = (seq: number): TimelineItem => ({ id: `u${seq}`, type: "user_text", seq, content: `user ${seq}` });
const tool = (id: string): TimelineItem => ({ id: `tool-${id}`, type: "tool", toolCall: { callId: id, status: "complete" } });
const rows = [{ seq: 1, role: "user", mindfs_id: "turn1" }, { seq: 3, role: "user", mindfs_id: "turn2" }];
const block = (id: string, extra = {}) => ({ seq: 1, pos: Number(id), type: "steer", text: `more${id}`, steer_queue_id: id, mindfs_id: "turn1", steer_status: "confirmed" as const, ...extra });
describe("projectSteerTimeline", () => {
  it("restricts duplicate tool IDs to the original turn", () => {
    const out = projectSteerTimeline([user(1), tool("same"), user(3), tool("same")], rows, { "1": [block("1", { steer_anchor_tool: "same" })] });
    expect(out.map(item => item.id)).toEqual(["u1", "tool-same", "steer:1:turn1:1", "u3", "tool-same"]);
  });
  it("splits Unicode at UTF-16 progress and orders consecutive additions", () => {
    const items: TimelineItem[] = [user(1), { id: "a", type: "assistant_text", content: "中😀after" }, user(3)];
    const out = projectSteerTimeline(items, rows, { "1": [block("1", { steer_anchor_kind: "assistant_text", steer_anchor_offset: 3 }), block("2", { steer_anchor_kind: "assistant_text", steer_anchor_offset: 3 })] });
    expect(out.map(item => item.type === "user_text" || item.type === "assistant_text" ? item.content : "")).toEqual(["user 1", "中😀", "more1", "more2", "after", "user 3"]);
  });
  it("skips blocks without the original user row", () => {
    const items = [user(3)];
    expect(projectSteerTimeline(items, rows, { "1": [block("1")] })).toEqual(items);
  });
});
