import { beginReplySnapshot } from "../src/shared/sessionRevision";
import { applyTurnCompletion } from "../src/app/applyTurnCompletion";
import { expect, it } from "vitest";
import { handleSessionUserMessage } from "../src/app/realtimeWsUserMessage";
import { composeLoadedExchanges, isSamePendingEcho } from "../src/services/session/sessionExchangeMerge";
import { computeTailOverlay, composeWindowAndOverlay } from "../src/shared/sessionOverlay";

const optimistic = (id: string) => ({
  role: "user", content: "same", request_id: id, pending_ack: true,
});
const persisted = {
  ...optimistic("A"), pending_ack: false, seq: 7, mindfs_id: "turn", content: "normalized",
};

for (const order of ["WHW", "HWW", "WWH"]) {
  it(`reconciles each frame ${order}`, () => {
    const ref = (current: unknown) => ({ current });
    const noop = () => {};
    const cache: { s: { exchanges: any[] } } = {
      s: { exchanges: [optimistic("A"), optimistic("B")] },
    };
    const ctx = {
      refs: {
        sessionCacheRef: ref(cache), sessionsRef: ref([]), currentSessionRef: ref(null),
        selectedSessionRef: ref(null), currentRootNodeIdRef: ref("A"),
      },
      setters: { setMultiProjectSessionPending: noop },
      actions: { bumpCacheVersion: noop, loadSessionsForRoot: noop },
      values: { rootSessionKey: () => "s" },
    };
    const old = beginReplySnapshot(order);
    ctx.refs.currentRootNodeIdRef.current = order;
    for (const step of order) {
      if (step === "H") {
        cache.s.exchanges = composeLoadedExchanges([persisted], cache.s.exchanges, true);
      } else {
        handleSessionUserMessage(ctx as any, {}, {
          session_key: "s", root_id: "r", exchange: persisted, epoch: "e", revision: 12,
        });
      }
      expect(cache.s.exchanges.map(x => x.request_id)).toEqual(["A", "B"]);
      expect(cache.s.exchanges[0].seq).toBe(7);
    }
    expect(old({epoch:"e", revision:10})).toBe(false);
    const done = (revision:number) => applyTurnCompletion(ctx as any,order,"r","s",{epoch:"e",revision});
    expect(done(11)).toBe(false);
    expect(done(13)).toBe(true);
    expect(beginReplySnapshot(order)({epoch:"e",revision:12})).toBe(false);
  });
}

it("window claim works without cache mutation", () => {
  const win = [persisted], exchanges = [optimistic("A"), optimistic("B")];
  const tail = computeTailOverlay({ visibleExchanges: win, exchanges });
  expect(composeWindowAndOverlay(win, tail).map(x => x.request_id)).toEqual(["A", "B"]);
});

it("accepted only settles its own echo", () => {
  expect(isSamePendingEcho(optimistic("B"), { requestId: "A", message: "same" })).toBe(false);
});
