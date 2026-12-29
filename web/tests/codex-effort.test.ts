import { expect, test, vi } from "vitest";
import { fetchAgentCatalog, fetchAgents } from "../src/services/agent/agents";

vi.mock("../src/services/net/base", () => ({ appPath: (path: string) => path }));
vi.mock("../src/services/net/api", () => ({
  protectedAPIReady: () => true,
  protectedJSON: async () => [{
    name: "codex", supports_fast_service: true, efforts: ["high", "persistent"],
    models: [
      { id: "gpt-6.3-astra", supportEffort: true, efforts: ["high", "ultra", "Persistent", "persistent", ""] },
      { id: "other", supportEffort: true, efforts: ["high"] },
    ],
  }],
}));

test("ordinary Codex preserves Persistent only where advertised", async () => {
  for (const load of [fetchAgents, fetchAgentCatalog]) {
    const [codex] = await load(true);
    expect(codex.efforts).toEqual(["high", "persistent"]);
    expect(codex.models?.[0].efforts).toEqual(["high", "ultra", "persistent"]);
    expect(codex.models?.[1].efforts).toEqual(["high"]);
    expect(codex.supports_fast_service).toBe(true);
  }
});
