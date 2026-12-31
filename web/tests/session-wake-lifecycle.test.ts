import { beforeEach, expect, it, vi } from "vitest";

const harness = vi.hoisted(() => ({ effects: [] as Array<() => void | (() => void)>, setters: [] as Array<ReturnType<typeof vi.fn>>, fetch: vi.fn(), cancel: vi.fn() }));
vi.mock("react", () => ({
  useEffect: (effect: () => void | (() => void)) => { harness.effects.push(effect); },
  useState: (initial: unknown) => { const setter = vi.fn(); harness.setters.push(setter); return [initial, setter]; },
  useRef: (initial: unknown) => ({ current: initial }),
}));
vi.mock("../src/services/session/sessionWakeApi", () => ({ fetchSessionWake: harness.fetch, cancelSessionWake: harness.cancel }));
import { useSessionWake } from "../src/hooks/useSessionWake";

beforeEach(() => { harness.effects.length = 0; harness.setters.length = 0; harness.fetch.mockReset(); harness.cancel.mockReset(); });

it("ignores an old session's late read and cancellation result after unmount", async () => {
  let finishRead!: (value: unknown) => void;
  let finishCancel!: (value: unknown) => void;
  harness.fetch.mockReturnValue(new Promise(resolve => { finishRead = resolve; }));
  harness.cancel.mockReturnValue(new Promise(resolve => { finishCancel = resolve; }));
  const control = useSessionWake("root-a", "session-a", "node-a");
  const cleanup = harness.effects.map(effect => effect());
  const pendingCancel = control.cancel("wake-a");
  expect(harness.cancel).toHaveBeenCalledWith("root-a", "session-a", "wake-a", "node-a");
  cleanup.forEach(fn => fn?.());
  harness.setters.forEach(setter => setter.mockClear());
  finishRead({ id: "wake-a" });
  finishCancel({ id: "wake-a", status: "cancelled" });
  await pendingCancel;
  await Promise.resolve();
  expect(harness.setters.every(setter => setter.mock.calls.length === 0)).toBe(true);
});
