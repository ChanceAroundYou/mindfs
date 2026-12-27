import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../src/services/net/controlPlane", () => ({
  controlPath: (path: string, query?: URLSearchParams) => `control:${path}${query ? `?${query}` : ""}`,
}));
vi.mock("../src/services/net/base", () => ({
  appURL: (path: string, query: URLSearchParams, nodeId: string) => `node:${nodeId}:${path}?${query}`,
}));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "root-node" }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: vi.fn().mockResolvedValue([]) }));

import { fetchCandidates } from "../src/services/candidates";
import { protectedJSON } from "../src/services/net/api";
import { deletePrompt, savePrompt } from "../src/services/prompts";

beforeEach(() => vi.mocked(protectedJSON).mockClear());

describe("candidate routing", () => {
  it("reads account prompts from the control plane even for a remote project", async () => {
    await fetchCandidates({ rootId: "remote-root", nodeId: "remote", type: "prompt", query: "hello" });
    expect(protectedJSON).toHaveBeenCalledWith("control:/api/candidates?root=remote-root&type=prompt&q=hello", expect.anything());
  });

  it.each(["file", "skill", "command"] as const)("keeps %s candidates on their project node", async (type) => {
    await fetchCandidates({ rootId: "remote-root", nodeId: "remote", type, query: "x", agent: "codex" });
    expect(vi.mocked(protectedJSON).mock.calls[0][0]).toMatch(/^node:remote:\/api\/candidates\?/);
  });

  it("writes and deletes on the control plane and fetches fresh results after switching nodes", async () => {
    await savePrompt("shared");
    await fetchCandidates({ rootId: "first", nodeId: "one", type: "prompt", query: "" });
    await deletePrompt("shared");
    await fetchCandidates({ rootId: "second", nodeId: "two", type: "prompt", query: "" });
    const calls = vi.mocked(protectedJSON).mock.calls;
    expect(calls[0]).toEqual(["control:/api/prompts", expect.objectContaining({ method: "POST", body: '{"text":"shared"}' })]);
    expect(calls[1][0]).toBe("control:/api/candidates?root=first&type=prompt");
    expect(calls[2]).toEqual(["control:/api/prompts", expect.objectContaining({ method: "DELETE", body: '{"text":"shared"}' })]);
    expect(calls[3][0]).toBe("control:/api/candidates?root=second&type=prompt");
  });
});
