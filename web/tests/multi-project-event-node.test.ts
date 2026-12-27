import { expect, it, vi } from "vitest";
import { createRealtimeWsHandlers } from "../src/app/realtimeWsHandlers";
import { createSessionMetaHandlers } from "../src/app/realtimeWsSessionMeta";

it("targets created/imported events and falls back to all nodes when untagged", () => {
  const reload = vi.fn();
  const ctx: any = { refs: { currentRootIdRef: { current: "other" } }, setters: {},
    actions: { scheduleMultiProjectSessionReload: reload },
    values: { multiProjectSessionsEnabled: true } };
  const handlers = createRealtimeWsHandlers(ctx, {} as any);
  handlers["session.created"]({}, { root_id: "r", _nodeId: "node-a" });
  handlers["session.imported"]({}, { root_id: "r", nodeId: "node-b" });
  handlers["session.created"]({}, { root_id: "r" });
  expect(reload.mock.calls).toEqual([["node-a"], ["node-b"], [undefined]]);
});

it("targets archive events using the socket node tag", () => {
  const reload = vi.fn();
  const ctx: any = { refs: { sessionCacheRef: { current: {} } },
    setters: { sessionWrites: { removeItems: vi.fn() } },
    actions: { bumpCacheVersion: vi.fn(), scheduleMultiProjectSessionReload: reload },
    values: { multiProjectSessionsEnabled: true, rootSessionKey: () => "r::s" } };
  const handlers = createSessionMetaHandlers(ctx, {} as any);
  handlers["session.meta.updated"]({}, { root_id: "r", session: { key: "s", archived_at: "now" }, _nodeId: "node-a" });
  expect(reload).toHaveBeenCalledWith("node-a");
});

it("keeps the remaining session event refreshes node-scoped and connect refreshes global", async () => {
  const { readFileSync } = await import("node:fs");
  const read = (name: string) => readFileSync(new URL(`../src/app/${name}`, import.meta.url), "utf8");
  const handlers = read("realtimeWsHandlers.ts");
  const section = (start: string, end: string) => handlers.slice(handlers.indexOf(start), handlers.indexOf(end));
  expect(section('"session.done":', '"session.user_message":')).toContain('scheduleMultiProjectSessionReload(realtimeEventNode(payload))');
  expect(section('"ws.connected":', '"ws.reconnecting":')).toContain('scheduleMultiProjectSessionReload()');
  expect(section('"nodes.changed":', '"root.changed":')).toContain('scheduleMultiProjectSessionReload()');
  expect(read("realtimeWsSessionMeta.ts").match(/scheduleMultiProjectSessionReload\(realtimeEventNode\(payload\)\)/g)).toHaveLength(2);
  expect(read("realtimeWsUserMessage.ts")).toContain('scheduleMultiProjectSessionReload(realtimeEventNode(payload))');
});
