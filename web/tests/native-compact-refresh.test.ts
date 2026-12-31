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
  h.fetch.mockClear();
  h.fetch.mockResolvedValue({});
  useContextSaving({ sessionKey: "s", rootId: "r", nodeId: "fn" });
  expect(h.fetch).toHaveBeenCalledTimes(1);
  h.listener!("pc");
  expect(h.fetch).toHaveBeenCalledTimes(1);
  h.listener!("fn");
  expect(h.fetch).toHaveBeenCalledTimes(2);
  expect(h.fetch).toHaveBeenLastCalledWith("s", "r", "fn");
});

it("waits for a real project Router session while ordinary chat keeps refreshing", () => {
  h.fetch.mockClear();
  h.fetch.mockResolvedValue({});
  useContextSaving({ sessionKey: "router-p-placeholder", rootId: "r", nodeId: "fn", project: true });
  h.listener!("fn");
  expect(h.fetch).not.toHaveBeenCalled();
  useContextSaving({ sessionKey: "router-p-placeholder", rootId: "r", nodeId: "fn", project: true, projectSessionAvailable: true });
  expect(h.fetch).toHaveBeenCalledWith("router-p-placeholder", "r", "fn");
  h.fetch.mockClear();
  useContextSaving({ sessionKey: "ordinary", rootId: "r", nodeId: "fn" });
  expect(h.fetch).toHaveBeenCalledWith("ordinary", "r", "fn");
});
