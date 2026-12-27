import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { createRealtimeWsSessionStreamHandler, flushPendingChunks } from "../src/app/realtimeWsSessionStream";

const ref = (current: any) => ({ current });
function harness(exchanges: any[] = []) {
  const cache: Record<string, any> = { "r|s": { key: "s", exchanges } };
  const ctx: any = {
    refs: { currentRootIdRef: ref("r"), currentRootNodeIdRef: ref("n"), pendingBySessionRef: ref({}), sessionCacheRef: ref(cache) },
    setters: { setMultiProjectSessionGroups: (f: any) => f([]), sessionWrites: { canonicalPatch: () => {} } },
    actions: {
      appendAgentChunkForSession: (_r: string, _s: string, text: string, _meta: any, _timestamp: any, id: string) => {
        const rows = cache["r|s"].exchanges;
        const last = rows[rows.length - 1];
        if (last?.role === "agent" && last.mindfs_id === id && !last.seq) last.content += text;
        else rows.push({ role: "agent", content: text, mindfs_id: id });
      },
      bumpCacheVersion: () => {}, getNodeIdForRoot: () => "n", markSessionPending: () => {}, resolveRootForSessionKey: () => "r",
    },
    values: { rootSessionKey: (r: string, s: string) => `${r}|${s}`, t: (s: string) => s },
  };
  const handler = createRealtimeWsSessionStreamHandler(ctx, { handleSessionStreamDone: () => false });
  const emit = (type: string, data: any, id = "m") => handler({ root_id: "r", session_key: "s", _nodeId: "n", _replay: true, event: { type, mindfs_id: id, data } });
  return { cache, emit, rows: () => cache["r|s"].exchanges };
}
beforeEach(() => vi.useFakeTimers());
afterEach(() => { flushPendingChunks(); vi.useRealTimers(); });

test("flush 缓冲后将正文整体替换，连续修正和空正文均生效", () => {
  const h = harness();
  h.emit("message_chunk", { content: "AB" });
  h.emit("message_correction", { turnContent: "DE" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["DE"]);
  h.emit("message_correction", { turnContent: "ABCDE" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["ABCDE"]);
  h.emit("message_correction", { turnContent: "" });
  expect(h.rows().map((r: any) => r.content)).toEqual([""]);
});

test("共同前后缀保留思考和工具锚点，并保护其他回合及持久行", () => {
  const h = harness([
    { role: "agent", seq: 1, mindfs_id: "m", content: "persisted" },
    { role: "agent", mindfs_id: "other", content: "other" },
    { role: "agent", mindfs_id: "m", content: "hello " },
    { role: "thought", mindfs_id: "m", content: "thinking" },
    { role: "agent", mindfs_id: "m", content: "old" },
    { role: "tool", mindfs_id: "m", content: "tool" },
    { role: "agent", mindfs_id: "m", content: " end" },
  ]);
  h.emit("message_correction", { turnContent: "hello new text end" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["persisted", "other", "hello ", "thinking", "new text", "tool", " end"]);
});

test("没有先前正文的快照也能恢复，错误载荷不改变内容", () => {
  const h = harness([{ role: "thought", mindfs_id: "m", content: "think" }]);
  h.emit("message_correction", { turnContent: "restored" });
  h.emit("message_correction", {});
  expect(h.rows().map((r: any) => r.content)).toEqual(["think", "restored"]);
});

test("已持久化的回合不额外合成瞬时正文", () => {
  const h = harness([{ role: "agent", seq: 2, mindfs_id: "m", content: "saved" }]);
  h.emit("message_correction", { turnContent: "corrected" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["saved"]);
});

test("中文和非 BMP 字符修正不拆开代理对", () => {
  const h = harness([
    { role: "agent", mindfs_id: "m", content: "你好" },
    { role: "thought", mindfs_id: "m", content: "思考" },
    { role: "agent", mindfs_id: "m", content: "😀尾" },
    { role: "tool", mindfs_id: "m", content: "工具" },
    { role: "agent", mindfs_id: "m", content: "结束" },
  ]);
  h.emit("message_correction", { turnContent: "你好😁新尾结束" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["你好", "思考", "😁新尾", "工具", "结束"]);
});

test("回放无缓存时可由完整正文恢复", () => {
  const h = harness();
  delete h.cache["r|s"];
  h.emit("message_correction", { turnContent: "完整正文" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["完整正文"]);
});

test("替换区跨工具时将锚点落在替换文本之后", () => {
  const h = harness([
    { role: "agent", mindfs_id: "m", content: "aX" },
    { role: "tool", mindfs_id: "m", content: "tool" },
    { role: "agent", mindfs_id: "m", content: "Yb" },
  ]);
  h.emit("message_correction", { turnContent: "aZb" });
  expect(h.rows().map((r: any) => r.content)).toEqual(["aZ", "tool", "b"]);
});
