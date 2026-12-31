import { describe, expect, it, vi } from "vitest";

vi.mock("../src/services/net/base", () => ({ appURL: (path: string, params: URLSearchParams, node?: string) => `${node}:${path}?${params}` }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "fallback" }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: vi.fn(async () => null) }));
import { protectedJSON } from "../src/services/net/api";
import { fetchSessionWake, cancelSessionWake } from "../src/services/session/sessionWakeApi";

describe("session wake API", () => {
  it("targets the session's node and encodes the root and session", async () => {
    await fetchSessionWake("root /1", "key /1", "node1");
    expect(protectedJSON).toHaveBeenLastCalledWith("node1:/api/session-wakes/key%20%2F1?root=root+%2F1");
  });
  it("cancels only the identified wake on the same node", async () => {
    await cancelSessionWake("root", "key", "wake /1", "node2");
    expect(protectedJSON).toHaveBeenLastCalledWith("node2:/api/session-wakes/key?root=root&id=wake+%2F1", { method: "DELETE" });
  });
});
