import { describe, expect, it } from "vitest";
import { NodeRequestFlights } from "../src/app/nodeRequestFlights";
import { applyPendingToMultiProjectGroups, mergeReplyingStateByNode } from "../src/app/appSession";

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => { resolve = r; });
  return { promise, resolve };
}

describe("node request flights", () => {
  it("coalesces initial calls per node and follows in-flight invalidations once", async () => {
    const flights = new NodeRequestFlights();
    const first = deferred();
    const second = deferred();
    const calls: string[] = [];
    const loadA = async () => { calls.push("a"); await (calls.filter(x => x === "a").length === 1 ? first.promise : second.promise); };
    const a = flights.run("a", false, loadA);
    const duplicate = flights.run("a", false, loadA);
    const b = flights.run("b", false, async () => { calls.push("b"); });
    await Promise.resolve();
    expect(calls).toEqual(["a", "b"]);
    flights.run("a", true, loadA);
    flights.run("a", true, loadA);
    first.resolve();
    await Promise.resolve(); await Promise.resolve();
    expect(calls).toEqual(["a", "b", "a"]);
    second.resolve();
    await Promise.all([a, duplicate, b]);
    await flights.run("a", false, async () => { calls.push("a-new"); });
    expect(calls).toEqual(["a", "b", "a", "a-new"]);
  });
  it("keeps equal state references but clears a successful empty node", () => {
    const previous = { "a::root::session": true, "b::root::session": true };
    expect(mergeReplyingStateByNode(previous, { "a::root::session": true }, ["a"])).toBe(previous);
    expect(mergeReplyingStateByNode(previous, {}, ["a"])).toEqual({ "b::root::session": true });
  });
  it("keeps unchanged rows and clears pending and known Ask state", () => {
    const groups: any = [{ rootId: "root", _nodeId: "a", sessions: [{ key: "s", pending: true, awaiting_answer: true, aux_flags: { ask_user_waiting: true, has_plan: false, has_todos: false, has_task: false } }] }];
    const pending = { "a::root::s": true };
    const awaiting = { "a::root::s": true };
    expect(applyPendingToMultiProjectGroups(groups, pending, awaiting)).toBe(groups);
    const cleared = applyPendingToMultiProjectGroups(groups, {}, { "a::root::s": false });
    expect(cleared[0].sessions[0]).toMatchObject({ pending: false, awaiting_answer: false, aux_flags: { ask_user_waiting: false } });
  });
});
