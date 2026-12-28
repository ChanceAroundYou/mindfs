import { describe, expect, it } from "vitest";
import { combineWindowBlocks, createSteerConfirmationStore, mergeConfirmedSteer, mergeSteerHistory } from "../src/services/session/sessionSteerResult";

const row = { seq: 10, role: "user", mindfs_id: "turn", content: "original" };
const event = { rootId: "r", sessionKey: "s", queueId: "q", userSeq: 10, mindfsId: "turn", content: "added" };
const server = { "10": [{ seq: 10, pos: 0, type: "text", text: "revised" }] };

describe("confirmed steer history", () => {
  it("preserves only confirmed appends on the same persistent user row", () => {
    const previous = mergeConfirmedSteer({}, [row], event);
    const merged = mergeSteerHistory(server, [row], previous, [row]);
    expect(merged["10"].map(block => block.text)).toEqual(["revised", "\n\nadded"]);
    for (const changed of [{ ...row, mindfs_id: "other" }, { ...row, role: "assistant" }, { ...row, seq: 11 }]) {
      expect(mergeSteerHistory(server, [changed], previous, [row])).toEqual(server);
    }
  });
  it("drops old blocks when a replaced row has no server blocks", () => {
    const previous = mergeConfirmedSteer({}, [row], event);
    const changed = { ...row, mindfs_id: "new-turn" };
    const base = combineWindowBlocks(previous, {}, [changed]);
    expect(mergeSteerHistory(base, [changed], previous, [row])).toEqual({});
  });
  it("applies confirmations arriving before the row and deduplicates persisted echoes", () => {
    const store = createSteerConfirmationStore();
    store.add("account/node/root/session", event);
    expect(mergeSteerHistory({}, [], {}, [], store.get("account/node/root/session"))).toEqual({});
    const merged = mergeSteerHistory(server, [row], {}, [], store.get("account/node/root/session"));
    const echoed = mergeSteerHistory(merged, [row], merged, [row], store.get("account/node/root/session"));
    expect(echoed["10"].filter(block => block.steer_queue_id === "q")).toHaveLength(1);
    expect(store.get("other/account/node/root/session")).toEqual([]);
    store.clear("account/node/root/session");
    expect(store.get("account/node/root/session")).toEqual([]);
  });
});

it("settles sent and accepts a valid confirmation after an incomplete one", async () => {
  const { createSteerResultHandler } = await import("../src/app/realtimeWsSteerResult");
  const { subscribeSettledSteer, appSteerConfirmations } = await import("../src/services/session/sessionSteerResult");
  const settled: string[] = [];
  const unsubscribe = subscribeSettledSteer(value => settled.push(value.queueId));
  const cache = { current: { "node::r::s": { exchanges: [row], blocks: {} } } };
  let reloads = 0;
  const handle = createSteerResultHandler({ refs: { sessionCacheRef: cache }, actions: { bumpCacheVersion() {} }, values: { rootSessionKey: () => "node::r::s" } } as any, async () => { reloads++; });
  const base = { root_id: "r", session_key: "s", queue_id: "q", _nodeId: "node" };
  handle({}, { ...base, status: "sent" });
  expect(settled).toEqual(["q"]);
  handle({}, { ...base, status: "confirmed" });
  handle({}, { ...base, status: "confirmed", user_seq: 10, mindfs_id: "turn", content: "added" });
  expect(reloads).toBe(1);
  expect((cache.current["node::r::s"].blocks as Record<string, { text?: string }[]>)["10"].map(block => block.text)).toEqual(["original", "\n\nadded"]);
  unsubscribe();
  appSteerConfirmations.clearAll();
});

it("joins an early confirmation when the live user row arrives before HTTP", async () => {
  const { createSteerResultHandler } = await import("../src/app/realtimeWsSteerResult");
  const { handleSessionUserMessage } = await import("../src/app/realtimeWsUserMessage");
  const { appSteerConfirmations } = await import("../src/services/session/sessionSteerResult");
  const cache: Record<string, any> = {};
  const noop = () => {};
  const ctx = {
    refs: {
      sessionCacheRef: { current: cache }, sessionsRef: { current: [] }, currentSessionRef: { current: null },
      selectedSessionRef: { current: null }, currentRootNodeIdRef: { current: "n" },
    },
    setters: { setMultiProjectSessionPending: noop },
    actions: { bumpCacheVersion: noop, loadSessionsForRoot: noop },
    values: { rootSessionKey: () => "n::r::s" },
  } as any;
  const base = { root_id: "r", session_key: "s", _nodeId: "n" };
  createSteerResultHandler(ctx, async () => {})({}, {
    ...base, queue_id: "q", status: "confirmed", user_seq: 10, mindfs_id: "turn", content: "added",
  });
  expect(cache).toEqual({});
  handleSessionUserMessage(ctx, {}, { ...base, exchange: row, session: {name:"chat"} });
  expect(cache["n::r::s"].blocks["10"].map((b:any)=>b.text)).toEqual(["original", "\n\nadded"]);
  appSteerConfirmations.clearAll();
});
