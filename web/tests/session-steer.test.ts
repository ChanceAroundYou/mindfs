import { hasQueuedContinuation } from "../src/app/sessionQueueContinuation";
import { describe, expect, it } from "vitest";
import { buildQueueSteerMessage } from "../src/services/session/sessionOutbound";
import { mergeConfirmedSteer } from "../src/services/session/sessionSteerResult";
import { blocksTextContent } from "../src/hooks/sessionBlocks";
import { buildBaseTimeline } from "../src/hooks/sessionTimeline";
import { parseSessionActivity } from "../src/shared/sessionActivity";
import type { SessionBlock } from "../src/shared/sessionTypes";

const event = { rootId: "r", sessionKey: "s", queueId: "q", userSeq: 1, mindfsId: "m", content: "add" };
const rows = [{ role: "user", seq: 1, mindfs_id: "m", content: "old" }];
describe("in-turn queued messages", () => {
  it("requires the server token and uses the existing WS envelope", () => {
    expect(buildQueueSteerMessage("r", "s", "q", "", "id")).toBeNull();
    expect(buildQueueSteerMessage("r", "s", "q", "token", "id")).toEqual({ id: "id", type: "session.queue.steer", payload: { root_id: "r", session_key: "s", queue_id: "q", steer_token: "token" } });
  });
  it("preserves AGY submission semantics in the ticket and replay", () => {
    expect(buildQueueSteerMessage("r", "s", "q", "token", "id", "agy_prompt")?.payload).toMatchObject({ steer_mode: "agy_prompt" });
    const blocks = mergeConfirmedSteer({}, rows, { ...event, status: "agy_sent" });
    expect(buildBaseTimeline(rows, {}, blocks).at(-1)).toMatchObject({ type: "user_text", content: "add", steerStatus: "agy_sent" });
    expect(hasQueuedContinuation([{ id: "q", timestamp: "", content: "add", steer_mode: "agy_prompt", steer_state: "sent" }], false)).toBe(false);
  });
  it("adds tool_batch only when explicitly requested", () => {
    const normal = buildQueueSteerMessage("r", "s", "q", "token", "id");
    expect(normal?.payload).not.toHaveProperty("steer_mode");
    expect(buildQueueSteerMessage("r", "s", "q", "token", "id", "tool_batch")?.payload).toMatchObject({ steer_mode: "tool_batch" });
  });
  it("merges all user text blocks and treats replay and duplicate acknowledgements as the same addition", () => {
    const blocks: Record<string, SessionBlock[]> = { "1": [ { seq: 1, pos: 0, type: "text", text: "first " }, { seq: 1, pos: 1, type: "text", text: "second" } ] };
    const once = mergeConfirmedSteer(blocks, rows, event);
    expect(blocksTextContent(once["1"])).toBe("first second");
    expect(buildBaseTimeline(rows, {}, once).map(item => item.type === "user_text" ? item.content : "")).toEqual(["first second", "add"]);
    expect(mergeConfirmedSteer(once, rows, event)).toBe(once);
    expect(mergeConfirmedSteer(once, rows, { ...event, mindfsId: "other" })).toBe(once);
    expect(mergeConfirmedSteer(once, rows, { ...event, userSeq: 2 })).toBe(once);
    const twice = mergeConfirmedSteer(once, rows, { ...event, queueId: "q2" });
    expect(blocksTextContent(twice["1"])).toBe("first second");
    expect(buildBaseTimeline(rows, {}, twice).map(item => item.type === "user_text" ? item.content : "")).toEqual(["first second", "add", "add"]);
  });
  it("preserves old unblocked user content and accepts subagent activity", () => {
    const blocks = mergeConfirmedSteer({}, rows, event);
    expect(blocksTextContent(blocks["1"])).toBe("old");
    expect(buildBaseTimeline(rows, {}, blocks).map(item => item.type === "user_text" ? item.content : "")).toEqual(["old", "add"]);
    expect(parseSessionActivity({ kind: "subagent" })).toEqual({ kind: "subagent" });
  });
});

it("leaves authoritative queue snapshots untouched by delayed results and isolates node identities", async () => {
  const { createSteerResultHandler } = await import("../src/app/realtimeWsSteerResult");
  const cached = { key: "s", type: "chat", exchanges: rows, blocks: { "1": [{ seq: 1, pos: 0, type: "text", text: "original" }] } };
  const other = structuredClone(cached);
  const cache = { current: { "n1::r::s": cached, "n2::r::s": other } };
  const queue = { current: { "n1::r::s": [{ id: "q", content: "queued", steer_state: "rejected" }] } };
  const ctx = { refs: { sessionCacheRef: cache, queuedMessagesBySessionRef: queue }, actions: { bumpCacheVersion() {} }, values: { rootSessionKey: () => "n1::r::s" } } as any;
  const result = createSteerResultHandler(ctx, async () => {});
  result({}, { root_id: "r", session_key: "s", queue_id: "q", _nodeId: "n1", status: "unknown" });
  expect(queue.current["n1::r::s"][0].steer_state).toBe("rejected");
  result({}, { root_id: "r", session_key: "s", queue_id: "q", _nodeId: "n1", status: "confirmed", user_seq: 1, mindfs_id: "m", content: "add" });
  expect(blocksTextContent(cache.current["n1::r::s"].blocks["1"] as SessionBlock[])).toBe("original");
  expect(buildBaseTimeline(rows, {}, cache.current["n1::r::s"].blocks as Record<string, SessionBlock[]>).map(item => item.type === "user_text" ? item.content : "")).toEqual(["original", "add"]);
  expect(cache.current["n2::r::s"]).toEqual(other);
  result({}, { root_id: "r", session_key: "s", queue_id: "q", _nodeId: "n1", status: "confirmed", user_seq: 1, mindfs_id: "m", content: "add" });
  expect(cache.current["n1::r::s"].blocks["1"]).toHaveLength(2);
});


it("keeps the pending indicator only for a real queued continuation", () => {
  const item = { id: "q", content: "text", timestamp: "" };
  expect(hasQueuedContinuation([item], false)).toBe(true);
  expect(hasQueuedContinuation([{ ...item, steer_state: "rejected" }], false)).toBe(true);
  expect(hasQueuedContinuation([item], true)).toBe(false);
  for (const state of ["sending", "sent", "unknown", "record_failed"] as const) {
    expect(hasQueuedContinuation([{ ...item, steer_state: state }], false)).toBe(false);
  }
  expect(hasQueuedContinuation([{ ...item, steer_token: "ticket" }], false)).toBe(false);
  expect(hasQueuedContinuation([{ ...item, steer_state: "sending" }, { ...item, id: "q2" }], false)).toBe(false);
  expect(hasQueuedContinuation([{ ...item, steer_state: "sent" }, { ...item, id: "q2" }], false)).toBe(true);
  expect(hasQueuedContinuation([], false, new Set(["hidden"]))).toBe(true);
});
