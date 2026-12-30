import { describe, it, expect } from "vitest";
import { overlaySteers, isSteerPreview, getSteerPreviews, updateSteerPreviews } from "../src/services/session/sessionSteerOverlay";
import { mergeConfirmedSteer } from "../src/services/session/sessionSteerResult";
import { projectSteerTimeline } from "../src/hooks/sessionSteerProjection";
import type { QueuedUserMessage, SessionBlock } from "../src/shared/sessionTypes";
const placement = { user_seq: 3, mindfs_id: "m", tool: "T", kind: "assistant_text" as const, offset: 3, timestamp: "2026-12-29T12:02:01.11Z" };
const row: QueuedUserMessage = { id: "one", content: "follow-up", timestamp: placement.timestamp, steer_placement: placement, steer_state: "sent", steer_mode: "agy_prompt" };
const users = [{ role: "user", seq: 3, mindfs_id: "m", content: "original" }];
const timeline = (blocks: Record<string, SessionBlock[]>) => projectSteerTimeline([
  {id:"u",type:"user_text",seq:3,content:"original"},
  {id:"t",type:"tool",toolCall:{callId:"T",status:"complete"}},
  {id:"a",type:"assistant_text",content:"中😀after"},
],users,blocks);
describe("in-turn delivery previews", () => {
  it("replaces the AGY queue row with one anchored bubble until the durable result arrives", () => {
    const queued = { ...row, id: "other", steer_state: undefined, steer_placement: undefined };
    const scope = "home::r::s";
    const incoming = [queued,row];
    updateSteerPreviews(scope,incoming);
    expect(incoming.filter(item => !isSteerPreview(item))).toEqual([queued]);
    expect(getSteerPreviews("other::r::s")).toBeUndefined();
    const input = {};
    const preview = overlaySteers(input,users,getSteerPreviews(scope));
    const before = timeline(preview);
    expect(before.map(i => "content" in i ? i.content : i.id)).toEqual(["original","t","中😀","follow-up","after"]);
    expect(before[3]).toMatchObject({steerStatus:"agy_sent"});
    expect(input).toEqual({});
    const persisted = mergeConfirmedSteer({},users,{rootId:"r",sessionKey:"s",userSeq:3,mindfsId:"m",queueId:"one",content:row.content,anchorTool:"T",anchorKind:"assistant_text",anchorOffset:3,timestamp:row.timestamp,status:"agy_sent"});
    expect(overlaySteers(persisted,users,[row])).toBe(persisted);
    updateSteerPreviews(scope,[]);
    expect(timeline(overlaySteers(persisted,users,getSteerPreviews(scope)))).toEqual(before);
    expect(overlaySteers({},[{...users[0],mindfs_id:"new"}],[row])).toEqual({});
  });
  it("keeps send order when receipts arrive in reverse order and withdraws a rejected preview", () => {
    const later = {...row,id:"two",content:"second",steer_placement:{...placement,timestamp:"2026-12-29T12:02:01.110017Z"}};
    const out=timeline(overlaySteers({},users,[later,row]));
    expect(out.slice(3,5).map(i=>i.id)).toEqual(["steer:3:m:one","steer:3:m:two"]);
    for(const state of ["unknown","sending","record_failed"] as const) {
      expect(timeline(overlaySteers({},users,[{...row,steer_state:state}]))[3]).toMatchObject({steerStatus:state});
    }
    expect(overlaySteers({},users,[{...row,steer_state:"rejected"}])).toEqual({});
    expect(isSteerPreview({...row,steer_placement:undefined})).toBe(false);
  });
  it("replays an AGY addition without an anchor as one ordinary user bubble", () => {
    const oldPlacement = { user_seq: 3, mindfs_id: "m" };
    const live: QueuedUserMessage = { ...row, id: "old-agy", steer_placement: oldPlacement };
    const preview = overlaySteers({}, users, [live]);
    const previewTimeline = timeline(preview);
    expect(preview["3"]).toContainEqual(expect.objectContaining({
      steer_queue_id: "old-agy", steer_status: "agy_sent", text: "follow-up",
      steer_anchor_tool: undefined, steer_anchor_kind: undefined,
    }));
    expect(previewTimeline.filter(item => item.type === "user_text" && item.content === "follow-up")).toHaveLength(1);
    expect(previewTimeline[1]).toMatchObject({ content: "follow-up", steerStatus: "agy_sent" });

    const replay = mergeConfirmedSteer(preview, users, {
      rootId: "r", sessionKey: "s", userSeq: 3, mindfsId: "m", queueId: "old-agy",
      content: live.content, status: "agy_sent",
    });
    expect(replay).toBe(preview);
    expect(timeline(replay).filter(item => item.type === "user_text" && item.content === "follow-up")).toHaveLength(1);
  });
});
