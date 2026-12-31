import { expect, it, vi } from "vitest";
const h = vi.hoisted(() => ({ request: vi.fn() }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: h.request }));
vi.mock("../src/services/net/base", () => ({ appPath: (path: string, node: string) => `${node}:${path}` }));
import { fetchNativeCompact, saveNativeCompact } from "../src/services/agent/nativeCompact";
it("uses explicit node routing and the enabled payload", async () => {
  h.request.mockResolvedValue({ available: true, enabled: false });
  await fetchNativeCompact("fn");
  await saveNativeCompact("pc", false);
  expect(h.request).toHaveBeenNthCalledWith(1, "fn:/api/agents/antigravity/native-compact");
  expect(h.request).toHaveBeenNthCalledWith(2, "pc:/api/agents/antigravity/native-compact", expect.objectContaining({ method: "PUT", body: '{"enabled":false}' }));
});
