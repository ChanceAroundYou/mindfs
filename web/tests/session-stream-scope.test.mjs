import { test, expect, vi } from "vitest";
import { SessionDispatcher } from "../src/services/session/sessionDispatcher";

function setup() {
  const scope = { node: "A", root: "r" };
  const d = new SessionDispatcher(() => scope.node, () => scope.root);
  const send = (type, payload = {}) => d.emitDecrypted(`session.${type}`, "s", {root_id:scope.root, session_key:"s", ...payload}, {});
  const chunk = { type: "message_chunk", mindfs_id: "old", data: { content: "x" } };
  return { scope, d, send, chunk };
}

test.each(["done", "error"])("%s drains queued notifications before listeners can remount", type => {
  const { d, send, chunk } = setup();
  send("stream", {event: chunk});
  const onStream = vi.fn();
  d.subscribeEvents(() => d.subscribe("s", {onStream}));
  send(type);
  expect(onStream).not.toHaveBeenCalled();
  expect(d.isSessionStreaming("s")).toBe(false);
});

test.each(["node", "root"])("%s switch isolates subscriptions, activity and the pre-mount queue", field => {
  const { d, scope, send, chunk } = setup();
  send("stream", {event: chunk});
  const saved = scope[field];
  scope[field] = "other";
  const onStream = vi.fn();
  d.subscribe("s", {onStream});
  expect(d.isSessionStreaming("s")).toBe(false);
  scope[field] = saved;
  send("stream", {event: chunk});
  expect(onStream).not.toHaveBeenCalled();
  const original = vi.fn();
  d.subscribe("s", {onStream: original});
  expect(original).toHaveBeenCalledTimes(2);
});

test.each([{reset:true}, {background:true}])("%o batch updates content only", flags => {
  const { d, send, chunk } = setup();
  const content = vi.fn();
  d.subscribeEvents(e => { if (e.type === "session.stream") content(e.payload); });
  send("stream", {...flags, events:[chunk]});
  expect(content).toHaveBeenCalledWith(expect.objectContaining({event:chunk}));
  expect(d.isSessionStreaming("s")).toBe(false);
  const onStream = vi.fn();
  d.subscribe("s", {onStream});
  expect(onStream).not.toHaveBeenCalled();
  send("stream", {events:[chunk]});
  expect(d.isSessionStreaming("s")).toBe(true);
  send("stream", {...flags, events:[{type:"error"}]});
  expect(onStream).toHaveBeenCalledTimes(1);
  expect(d.isSessionStreaming("s")).toBe(true);
});

test("late output of a completed turn remains content, not new activity", () => {
  const { d, send, chunk } = setup();
  send("done", {turn_id:"old", execution_id:"e1"});
  const content = vi.fn();
  d.subscribeEvents(e => { if (e.type === "session.stream") content(e.payload); });
  send("stream", {event:chunk});
  expect(content).toHaveBeenCalledWith(expect.objectContaining({background:true, event:chunk}));
  expect(d.isSessionStreaming("s")).toBe(false);
  send("user_message", {exchange: {mindfs_id:"old"}, execution_id:"e2"});
  send("stream", {event:chunk});
  expect(d.isSessionStreaming("s")).toBe(true);
});


test("stale completion and error events cannot clear a later execution", () => {
  const { d, send, chunk } = setup();
  const a = {epoch:"epoch", revision:3, execution_id:"e1", turn_id:"old"};
  const b = {epoch:"epoch", revision:4, execution_id:"e2", turn_id:"new"};
  send("stream", {...b, event:{...chunk, mindfs_id:"new"}});
  const onDone = vi.fn();
  d.subscribe("s", {onDone});
  send("done", a);
  send("stream", {...a, event:{type:"error"}});
  expect(onDone).not.toHaveBeenCalled();
  expect(d.isSessionStreaming("s")).toBe(true);
  send("done", {...b, revision:5});
  expect(onDone).toHaveBeenCalledTimes(1);
  expect(d.isSessionStreaming("s")).toBe(false);
});

test("a stream error is never queued as future output", () => {
  const { d, send } = setup();
  send("stream", {event:{type:"error"}});
  const onStream = vi.fn();
  d.subscribe("s", {onStream});
  expect(onStream).not.toHaveBeenCalled();
});
