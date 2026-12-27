import { SessionDispatcher } from "../src/services/session/sessionDispatcher";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { createRealtimeWsHandlers } from "../src/app/realtimeWsHandlers";
import { createRealtimeWsSessionStreamHandler, flushPendingChunks } from "../src/app/realtimeWsSessionStream";

const ref = (current: any) => ({ current });
function harness() {
  const log: string[][] = [];
  const cache: Record<string, any> = { "r|s": { key: "s", exchanges: [] } };
  const node = ref("n");
  const ctx: any = {
    refs: { currentRootIdRef: ref("r"), currentRootNodeIdRef: node, pendingBySessionRef: ref({}), sessionCacheRef: ref(cache) },
    setters: { setMultiProjectSessionGroups: (f: any) => f([]), sessionWrites: { canonicalPatch: () => {} } },
    actions: {
      appendAgentChunkForSession: (r: string, s: string, text: string) => log.push(["agent", r, s, text]),
      appendThoughtChunkForSession: (r: string, s: string, text: string) => log.push(["thought", r, s, text]),
      bumpCacheVersion: () => {}, getNodeIdForRoot: () => "n", markSessionPending: () => {}, resolveRootForSessionKey: () => "r",
    },
    values: { rootSessionKey: (r: string, s: string) => `${r}|${s}`, t: (s: string) => s },
  };
  const stream = createRealtimeWsSessionStreamHandler(ctx, { handleSessionStreamDone: () => false });
  const handlers = createRealtimeWsHandlers(ctx, { handleSessionStream: stream } as any);
  const chunk = (text: string, s = "s", type = "message_chunk") => handlers["session.stream"](null, { root_id: "r", session_key: s, _nodeId: node.current, _replay: true, event: { type, mindfs_id: "m", data: { content: text, id: "t" } } });
  const reset = (s = "s", node = "n", root = "r") => handlers["session.stream.reset"](null, { root_id: root, session_key: s, _nodeId: node });
  return { log, cache, chunk, reset, node, handlers };
}
beforeEach(() => vi.useFakeTimers());
afterEach(() => { flushPendingChunks(); vi.useRealTimers(); });

test("reset 丢弃未刷新的正文和思考，再应用完整快照", () => {
  const h = harness();
  h.chunk("AB"); h.chunk("old thought", "s", "thought_chunk");
  h.reset(); h.chunk("ABCDE"); h.chunk("new thought", "s", "thought_chunk");
  vi.advanceTimersByTime(16);
  expect(h.log).toEqual([["agent", "r", "s", "ABCDE"], ["thought", "r", "s", "new thought"]]);
});

test("相同 root 和会话键在不同节点的缓冲互不影响", () => {
  const h = harness();
  h.chunk("node one");
  h.node.current = "n2";
  h.chunk("node two");
  h.reset("s", "n2");
  vi.advanceTimersByTime(16);
  expect(h.log).toEqual([["agent", "r", "s", "node one"]]);
});

test("连续 reset 只保留最后一次快照，合法重复 chunk 保留", () => {
  const h = harness();
  h.chunk("old"); h.reset(); h.chunk("stale"); h.reset(); h.chunk("ha"); h.chunk("ha");
  vi.advanceTimersByTime(16);
  expect(h.log).toEqual([["agent", "r", "s", "haha"]]);
});

test("无缓存仍清空对应缓冲，不影响其他会话及被拒绝节点的 reset", () => {
  const h = harness();
  h.chunk("a", "missing"); h.chunk("keep", "other"); h.chunk("valid", "s");
  h.reset("missing"); h.reset("other", "other-node"); h.reset("s", "n", "");
  vi.advanceTimersByTime(16);
  expect(h.log).toEqual([["agent", "r", "other", "keep"], ["agent", "r", "s", "valid"]]);
});

test("同一帧内的思考与正文按到达顺序显示", () => {
  const h = harness();
  h.chunk("T1", "s", "thought_chunk"); h.chunk("A1");
  h.chunk("T2", "s", "thought_chunk"); h.chunk("A2");
  flushPendingChunks();
  expect(h.log.map(v => v[3])).toEqual(["T1","A1","T2","A2"]);
});

test.each([true,false])("迟到快照不能清空当前执行，空快照 %s", empty => {
  const h = harness();
  const ds = new SessionDispatcher(() => "n", () => "r");
  ds.subscribeEvents(e => (h.handlers as any)[e.type]?.(null, e.payload));
  const base = {root_id:"r", session_key:"s", epoch:"one"};
  const chunk = (content: string) => ({type:"message_chunk", mindfs_id:content, data:{content}});
  ds.emitDecrypted("session.stream","s",{...base,revision:12,execution_id:"new",event:chunk("NEW")},{});
  ds.emitDecrypted("session.stream","s",{...base,revision:10,execution_id:"old",events:empty?[]:[chunk("OLD")],reset:true},{});
  flushPendingChunks();
  expect(h.log.map(v => v[3])).toEqual(["NEW"]);
});
