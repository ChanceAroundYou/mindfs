import { afterEach, expect, it, vi } from "vitest";

const harness = vi.hoisted(() => ({
  unsubscribe: vi.fn(),
  handler: (_event: unknown) => {},
  cleanup: () => {},
}));
vi.mock("react", () => ({
  useCallback: (fn: unknown) => fn,
  useEffect: (effect: () => () => void) => { harness.cleanup = effect(); },
  useRef: (current: unknown) => ({ current }),
}));
vi.mock("../src/services/session", () => ({
  sessionService: { dispatcher: { subscribeEvents: (fn: typeof harness.handler) => {
    harness.handler = fn;
    return harness.unsubscribe;
  } } },
}));
vi.mock("../src/services/session/sessionWindowFetch", () => ({ coveredTailReset: () => false }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "pc-wsl" }));
import { useSessionTailRefresh } from "../src/components/session/useSessionTailRefresh";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("coalesces commits during a slow read, defers while reading history, and cancels on switch", () => {
  vi.useFakeTimers();
  const target = { addEventListener: vi.fn(), removeEventListener: vi.fn() };
  vi.stubGlobal("window", { ...target, setTimeout, clearTimeout });
  vi.stubGlobal("document", target);
  const reading = { current: true };
  const follow = { current: true };
  const refresh = vi.fn();
  useSessionTailRefresh({
    rootId: "r", sessionKey: "s", reading, tail: { current: null },
    isPrependingRef: { current: false }, shouldStickToBottomRef: follow,
    setRefreshToken: refresh, reconnectRead: { current: undefined }, reconnectReset: { current: undefined },
  });
  const notify = () => harness.handler({
    type: "session.tail.updated", sessionKey: "s",
    payload: { root_id: "r", session_key: "s", seq: 850, _nodeId: "pc-wsl" },
  });
  notify();
  vi.advanceTimersByTime(1800);
  notify();
  expect(refresh).not.toHaveBeenCalled();
  reading.current = false;
  follow.current = false;
  vi.advanceTimersByTime(2000);
  expect(refresh).not.toHaveBeenCalled();
  follow.current = true;
  vi.advanceTimersByTime(1300);
  expect(refresh).toHaveBeenCalledOnce();
  follow.current = false;
  notify();
  harness.cleanup();
  expect(harness.unsubscribe).toHaveBeenCalledOnce();
  expect(vi.getTimerCount()).toBe(0);
});
