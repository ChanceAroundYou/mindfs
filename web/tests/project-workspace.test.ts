import { describe, it, expect, vi } from "vitest";
import { fetchWorkspace, updateWorkspace } from "../src/services/task/projectWorkspace";
import { mergeExchanges, projectCounts } from "../src/components/task/useProjectWorkspace";
vi.mock("../src/services/net/api", () => ({ protectedFetch: (...a: Parameters<typeof fetch>) => fetch(...a) }));
vi.mock("../src/services/net/nodeRegistry", () => ({
  getNodeById: (id: string) => id === "edge" ? {id,relayUrl:"/relay/edge"} : null,
  nodeRouteBase: (node: {relayUrl:string} | null) => node?.relayUrl,
}));
vi.mock("../src/services/net/base", () => ({
  appURL: (url: string, q: URLSearchParams, node: string) => (node==="edge"?"/relay/edge":"") + url + "?" + q,
}));
vi.mock("../src/services/dialog", () => ({ confirmDialog: async () => false }));

describe("project workspace", () => {
  it.each(["project_origin", "project_account", "project_binding"])("preserves the workspace denial reason %s", async (code) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json({code}, {status: 403})));
    try {
      await expect(fetchWorkspace("x", "local")).rejects.toMatchObject({ reason: code });
    } finally { vi.unstubAllGlobals(); }
  });
  it("never routes a remote project with the same root to this controller", async () => {
    await expect(fetchWorkspace("x", "other")).rejects.toThrow();
    await expect(fetchWorkspace("x", "")).rejects.toThrow();
  });
  it("uses the selected relay for both the project view and confirmed write", async () => {
    const mock = vi.fn().mockResolvedValueOnce(Response.json({root_id:"x",token:"edge-v1",enabled:false}))
      .mockResolvedValueOnce(new Response(null,{status:204}));
    vi.stubGlobal("fetch",mock);
    try {
      const view=await fetchWorkspace("x","edge");
      await updateWorkspace("x","edge",view.token,{action:"initialize"});
      expect(mock.mock.calls.map(([url])=>url)).toEqual(Array(2).fill("/relay/edge/api/project-workspace?root_id=x"));
      await expect(fetchWorkspace("x","deleted")).rejects.toThrow();
      expect(mock).toHaveBeenCalledTimes(2);
    } finally {vi.unstubAllGlobals();}
  });
  it("checks response identity and posts the confirmed version only", async () => {
    const mock = vi
      .fn()
      .mockResolvedValueOnce(Response.json({ root_id: "other" }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", mock);
    try {
      await expect(fetchWorkspace("x", "local")).rejects.toThrow();
      await updateWorkspace("x", "local", "v1", { action: "message", request_id: "one", body: "test" });
      expect(mock.mock.calls[1][0]).toBe("/api/project-workspace?root_id=x");
      expect(JSON.parse(mock.mock.calls[1][1].body)).toEqual({
        action: "message",
        token: "v1",
        request_id: "one",
        body: "test",
      });
    } finally {
      vi.unstubAllGlobals();
    }
  });
  it("targets a single project message and surfaces stale stop requests", async () => {
    const mock = vi.fn().mockResolvedValueOnce(new Response(null, { status: 409 }));
    vi.stubGlobal("fetch", mock);
    try {
      await expect(updateWorkspace("x", "edge", "v1", { action: "stop", message_id: "pmsg_1" })).rejects.toThrow();
      expect(mock.mock.calls[0][0]).toBe("/relay/edge/api/project-workspace?root_id=x");
      expect(JSON.parse(mock.mock.calls[0][1].body)).toEqual({
        action: "stop", token: "v1", message_id: "pmsg_1",
      });
    } finally { vi.unstubAllGlobals(); }
  });
  it("merges a delayed answer by message id and keeps older pages", () => {
    const item = { id: "one", seq: 1, state: "received", body: "?" };
    const newer = { ...item, id: "two", seq: 2 };
    const answer = { ...newer, state: "processed", answer: "Yes" };
    expect(mergeExchanges([item, newer], [answer])).toEqual([item, answer]);
  });
  it("only counts this project's open and completed tasks", () => {
    const t = { root_id: "a", status: "running", id: "a" };
    expect(
      projectCounts("a", [
        t,
        { ...t, id: "b", status: "success" },
        { ...t, id: "c", root_id: "b" },
        { ...t, id: "d", archived_at: "x" },
        { ...t, id: "e", status: "cancelled" },
      ] as any),
    ).toEqual({ total: 2, done: 1, running: 1, waiting: 0 });
  });
});
