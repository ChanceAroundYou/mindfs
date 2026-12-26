import { describe, it, expect, vi } from "vitest";
import { fetchWorkspace, updateWorkspace } from "../src/services/task/projectWorkspace";
import { mergeExchanges, projectCounts } from "../src/components/task/useProjectWorkspace";
vi.mock("../src/services/net/api", () => ({ protectedFetch: (...a: Parameters<typeof fetch>) => fetch(...a) }));
vi.mock("../src/services/net/controlPlane", () => ({
  controlPath: (url: string, q: URLSearchParams) => url + "?" + q,
}));
vi.mock("../src/services/dialog", () => ({ confirmDialog: async () => false }));

describe("project workspace", () => {
  it("never routes a remote project with the same root to this controller", async () => {
    await expect(fetchWorkspace("x", "other")).rejects.toThrow();
    await expect(fetchWorkspace("x", "")).rejects.toThrow();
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
