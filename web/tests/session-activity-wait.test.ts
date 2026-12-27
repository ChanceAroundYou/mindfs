import { describe, expect, it, vi } from "vitest";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { confirmQueuedSend } from "../src/components/action/QueuedMessagesList";
import { SessionDispatcher } from "../src/services/session/sessionDispatcher";
import { beginActivitySnapshot, getSessionActivity, setNodeSessionActivities } from "../src/shared/sessionActivity";
import { SessionViewerWaitingIndicator, formatRemaining } from "../src/components/session/SessionViewerWaitingIndicator";
const key = "activity-test::root::session";
const wait = { kind: "scheduled_wait", wake_at_ms: 1_800_000_010_000 };
const make = () => new SessionDispatcher(() => "activity-test", () => "root");
const send = (d: SessionDispatcher, type: string, payload: object) => d.emitDecrypted(type, "session", { root_id: "root", epoch: "epoch", ...payload }, {});
describe("server activity", () => {
  it("restores replay, retains timer after text, and clears on terminal", () => {
    const d = make();
    send(d, "session.stream", { revision: 1, execution_id: "one", reset: true, events: [{ type: "message_chunk" }], activity: wait });
    expect(getSessionActivity(key)).toEqual(wait);
    send(d, "session.stream", { revision: 1, execution_id: "one", event: { type: "message_done" }, activity: wait });
    expect(getSessionActivity(key)).toEqual(wait);
    send(d, "session.done", { revision: 2, execution_id: "one" });
    expect(getSessionActivity(key)).toBeUndefined();
    send(d, "session.stream", { revision: 1, execution_id: "one", reset: true, events: [], activity: wait });
    expect(getSessionActivity(key)).toBeUndefined();
  });
  it("isolates executions and protects live events from an in-flight snapshot", () => {
    const d = make();
    send(d, "session.user_message", { revision: 3, execution_id: "two" });
    const accept = beginActivitySnapshot();
    send(d, "session.stream", { revision: 3, execution_id: "two", event: { type: "thought_chunk" }, activity: { kind: "thinking" } });
    expect(accept(key)).toBe(false);
    expect(accept("other::root::session")).toBe(true);
    send(d, "session.done", { revision: 2, execution_id: "one" });
    expect(getSessionActivity(key)).toEqual({ kind: "thinking" });
    setNodeSessionActivities("activity-test", [{ rootId: "root", sessionKey: "session", active: true, activity: { kind: "tool" } }], { epoch: "epoch", revision: 4 });
    expect(getSessionActivity(key)).toEqual({ kind: "tool" });
    setNodeSessionActivities("activity-test", [], { epoch: "epoch", revision: 5 });
    expect(getSessionActivity(key)).toBeUndefined();
  });
  it("shows an untruncated countdown and waits for confirmation after expiry", () => {
    vi.useFakeTimers(); vi.setSystemTime(1_800_000_000_000);
    const props = { isAwaiting: true, isStreaming: true, activity: wait, t: (k: string) => k };
    expect(renderToStaticMarkup(React.createElement(SessionViewerWaitingIndicator, props))).toContain("0:10");
    vi.setSystemTime(wait.wake_at_ms);
    expect(renderToStaticMarkup(React.createElement(SessionViewerWaitingIndicator, props))).toContain("session.activity.confirming");
    expect(formatRemaining(90_061_000)).toBe("25:01:01");
    vi.useRealTimers();
  });
});

it("requires confirmation before interrupting a queued message", async () => {
  const send = vi.fn();
  await confirmQueuedSend("q1", async () => false, send);
  expect(send).not.toHaveBeenCalled();
  await confirmQueuedSend("q1", async () => true, send);
  expect(send).toHaveBeenCalledOnce();
  expect(send).toHaveBeenCalledWith("q1");
});
