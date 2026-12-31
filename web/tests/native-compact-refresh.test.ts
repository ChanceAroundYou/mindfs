import { expect, it, vi } from "vitest";
const h = vi.hoisted(() => ({ listener: null as null | ((node: string) => void), fetch: vi.fn() }));
vi.mock("react", () => ({ useState: (initial: unknown) => [typeof initial === "function" ? (initial as () => unknown)() : initial, vi.fn()], useRef: (value: unknown) => ({ current: value }), useEffect: (effect: () => unknown) => { effect(); } }));
vi.mock("../src/services/net/api", () => ({ protectedAPIReady: () => true }));
vi.mock("../src/services/net/bootstrap", () => ({ bootstrapService: { subscribe: () => () => {} } }));
vi.mock("../src/services/net/nodeRegistry", () => ({ getActiveNode: () => ({ id: "pc" }), getSelfNodeId: () => "pc" }));
vi.mock("../src/services/agent/nativeCompact", () => ({ subscribeNativeCompact: (listener: (node: string) => void) => { h.listener = listener; return () => {}; } }));
vi.mock("../src/services/agent/contextSaving", () => ({ fetchSessionContextSaving: h.fetch, compactSession: vi.fn() }));
import { useContextSaving } from "../src/components/agent/useContextSaving";
it("refreshes only the session on the node whose setting was saved", () => {
  h.fetch.mockResolvedValue({});
  useContextSaving({ sessionKey: "s", rootId: "r", nodeId: "fn" });
  expect(h.fetch).toHaveBeenCalledTimes(1);
  h.listener!("pc");
  expect(h.fetch).toHaveBeenCalledTimes(1);
  h.listener!("fn");
  expect(h.fetch).toHaveBeenCalledTimes(2);
  expect(h.fetch).toHaveBeenLastCalledWith("s", "r", "fn");
});
