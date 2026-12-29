import { afterEach, describe, expect, it, vi } from "vitest";
import { beginActivitySnapshot, clearAllSessionActivities, hasBackgroundActivity, setNodeSessionActivities } from "../src/shared/sessionActivity";
import { scopeSessionKey } from "../src/shared/scope";
import { SessionViewerWaitingIndicator } from "../src/components/session/SessionViewerWaitingIndicator";
import { renderToStaticMarkup } from "react-dom/server";
import React from "react";
import { selectSessionTail } from "../src/components/session/sessionViewerFormat";

afterEach(() => vi.useRealTimers());
describe("background activity", () => {
  it("expires unchanged snapshots and isolates nodes and stale revisions", () => {
    vi.useFakeTimers(); vi.setSystemTime(Date.parse("2026-01-01T00:00:00Z"));
    const node = "background-node-a", key = scopeSessionKey(node, "root", "same");
    const other = scopeSessionKey("background-node-b", "root", "same");
    const row = { rootId: "root", sessionKey: "same", background: true, updatedAt: new Date().toISOString() };
    setNodeSessionActivities(node, [row], { epoch: "e", revision: 2 });
    expect(hasBackgroundActivity(key)).toBe(true);
    expect(hasBackgroundActivity(other)).toBe(false);
    setNodeSessionActivities(node, [], { epoch: "e", revision: 1 });
    expect(hasBackgroundActivity(key)).toBe(true);
    vi.advanceTimersByTime(90_001);
    setNodeSessionActivities(node, [row], { epoch: "e", revision: 3 });
    expect(hasBackgroundActivity(key)).toBe(false);
  });
  it("clears the previous node epoch and account, and rejects stale snapshots", () => {
    vi.useFakeTimers(); vi.setSystemTime(Date.parse("2026-01-01T00:00:00Z"));
    const node = "epoch-node", one = scopeSessionKey(node, "r", "one"), two = scopeSessionKey(node, "r", "two");
    const row = (sessionKey: string) => ({ rootId: "r", sessionKey, background: true, updatedAt: new Date().toISOString() });
    setNodeSessionActivities(node, [row("one"), row("two")], { epoch: "old", revision: 1 });
    setNodeSessionActivities(node, [row("one")], { epoch: "new", revision: 1 });
    expect(hasBackgroundActivity(one)).toBe(true);
    expect(hasBackgroundActivity(two)).toBe(false);
    setNodeSessionActivities(node, [row("two")], { epoch: "old", revision: 2 });
    expect(hasBackgroundActivity(two)).toBe(false);
    const accept = beginActivitySnapshot();
    clearAllSessionActivities();
    expect(hasBackgroundActivity(one)).toBe(false);
    expect(accept(one, { epoch: "new", revision: 2 })).toBe(false);
    setNodeSessionActivities(node, [row("one")], { epoch: "new", revision: 1 });
    expect(hasBackgroundActivity(one)).toBe(true);
  });
  it("suppresses only the latest completed turn when background is displayed", () => {
    const meta = { turnKey: "s1", completed: true, content: "reply" };
    const item = { id: "reply", type: "assistant_text" as const, content: "reply", turnMeta: meta };
    expect(selectSessionTail([item], true).skipActionsIndex).toBe(-1);
    expect(selectSessionTail([item], true, true).skipActionsIndex).toBe(0);
    expect(selectSessionTail([item, { id: "user", type: "user_text", content: "new" }], true, true).skipActionsIndex).toBe(-1);
  });
  it("gives the waiting-answer label priority over background", () => {
    const t = (s: string) => s;
    const markup = renderToStaticMarkup(React.createElement(SessionViewerWaitingIndicator, { isAwaiting: false, isStreaming: false, isAwaitingAnswer: true, isBackgroundActive: true, t }));
    expect(markup).toContain("session.awaitingAnswer");
    expect(markup).not.toContain("session.backgroundActivity");
  });
});
