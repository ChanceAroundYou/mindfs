import { readFileSync } from "node:fs";
import { test, expect, vi } from "vitest";
import { capture, locateReadingAnchor } from "../src/components/session/readingAnchor";
import { readingLimit, probeReadingAnchor } from "../src/components/session/readingWindow";

import { buildTimelineItemMeta } from "../src/components/session/buildTimelineItemMeta";
import { buildBaseTimeline } from "../src/hooks/sessionTimeline";
import { getSessionWindow } from "../src/services/session";

vi.mock("../src/services/session", () => ({ SESSION_WINDOW_SIZE: 8, getSessionWindow: vi.fn() }));

const user = { type: "user_text", id: "question", seq: 12 };
const call = { kind: "project", callId: "project-12-3" };
const tool = { type: "tool", id: call.callId, toolCall: call };

function captureLast(rows) {
  const wrapper = { dataset: { readingIndex: rows.length - 1 }, hasAttribute: () => true,
    querySelectorAll: () => [], getBoundingClientRect: () => ({top: -4, bottom: 50}) };
  return capture({ querySelectorAll: () => [wrapper], clientHeight: 200,
    getBoundingClientRect: () => ({top: 0}) }, rows);
}

test("Router tools retain their own position and fall back only to the owning prompt", () => {
  const anchor = captureLast([user, tool]);
  expect(anchor).toMatchObject({id: tool.id, motherId: user.id, seq: 12, offset: -4});
  expect(locateReadingAnchor([user, tool], anchor)).toBe(1);
  expect(locateReadingAnchor([user, {type:"tool_group",toolCalls:[call]}], anchor)).toBe(1);
  expect(locateReadingAnchor([user], anchor)).toBe(0);
  expect(locateReadingAnchor([{...user, id:"other"}], anchor)).toBe(-1);
  expect(captureLast([user, {type:"assistant_text"}, tool]).seq).toBe(0);
});

test("a tool moving into or out of a group must match both turn and call", () => {
  const turnMeta = {turnKey:"s16",seq:16};
  const single = {...tool, toolCall:{...call,kind:"read"}, turnMeta};
  const group = {id:"group",type:"tool_group",kind:"read",toolCalls:[single.toolCall],turnMeta};
  const saved = captureLast([single]);
  expect(locateReadingAnchor([group], saved)).toBe(0);
  expect(locateReadingAnchor([single], captureLast([group]))).toBe(0);
  expect(locateReadingAnchor([{...group,toolCalls:[{callId:"other"}]}], saved)).toBe(-1);
  expect(locateReadingAnchor([{...single,turnMeta:{turnKey:"s18"}}], saved)).toBe(-1);
});

test("deep reads shrink after the server applies its block budget", () => {
  expect(readingLimit(900, 10)).toBe(128);
  expect(readingLimit(890, 10, {minSeq:890,maxSeq:899,truncated:true})).toBe(20);
  expect(readingLimit(19, 10)).toBe(8);
});

test("定位失败只保留原阅读位置，不进入错误或重试提示通道", () => {
  const hook = readFileSync(new URL("../src/components/session/useTargetSeqScroll.ts", import.meta.url), "utf8");
  expect(hook).not.toMatch(/useReportError|reportError|session\.sync_failed|readingUnavailable|[tT]oast/);
  expect(hook).toContain("await keepPosition()");
  const styles = readFileSync(new URL("../src/components/session/sessionViewerStyles.ts", import.meta.url), "utf8");
  expect(styles).not.toContain("readingDelay");
});

test("steers keep the original turn clock and deep reading address", async () => {
  const exchange = { seq: 12, role: "user", content: "original", timestamp: "2026-12-29T01:00:00Z" };
  const [original] = buildBaseTimeline([exchange], {}, {});
  const steer = { id: "steer:12:t:q", type: "user_text", steerStatus: "confirmed", content: "more" };
  const timeline = [original, { type: "assistant_text", id: "a" }, steer];
  const anchor = captureLast(timeline);
  expect(anchor).toMatchObject({ seq: 12, motherId: original.id, id: steer.id });
  getSessionWindow.mockResolvedValue({ session: { exchanges: [exchange] } });
  expect(await probeReadingAnchor("root", "key", undefined, anchor)).toBe("present");
  expect(await probeReadingAnchor("root", "key", undefined, { ...anchor, motherId: "stale" })).toBe("missing");
  expect(locateReadingAnchor(timeline, anchor)).toBe(2);
  expect(locateReadingAnchor([original], anchor)).toBe(0);
  const meta = buildTimelineItemMeta([...timeline, { ...steer, timestamp: "later" }, { type: "assistant_text" }]);
  expect(meta[2].userIndex).toBe(2);
  expect(meta[4].prevUserTs).toBe(exchange.timestamp);
});
