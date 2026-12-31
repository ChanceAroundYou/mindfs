import { afterEach, beforeEach, expect, it, vi } from "vitest";

const fixture = vi.hoisted(() => ({
  nodes: [] as { id: string; name: string }[],
  user: "alice",
  subscribe: vi.fn(),
  requestAsks: vi.fn(),
  readTasks: vi.fn(),
  hooks: {} as Record<string, Function>,
}));

vi.mock("react", () => ({
  useCallback: (cb: Function, deps: unknown[]) => fixture.hooks.memo(() => cb, deps),
  useMemo: (...args: unknown[]) => fixture.hooks.memo(...args),
  useRef: (...args: unknown[]) => fixture.hooks.ref(...args),
  useState: (...args: unknown[]) => fixture.hooks.state(...args),
  useEffect: (...args: unknown[]) => fixture.hooks.effect(...args),
}));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => ({ id: fixture.user, username: fixture.user }) }));
vi.mock("../src/services/net/nodeRegistry", () => ({
  getNodes: () => fixture.nodes,
  getActiveNodeId: () => "a",
  isSelfNodeConnection: (node: { id: string }) => node.id === "a",
}));
vi.mock("../src/services/net/base", () => ({ appURL: (path: string, _: unknown, node: string) => node + path }));
vi.mock("../src/services/session", () => ({ sessionService: { dispatcher: { subscribeEvents: fixture.subscribe } } }));
vi.mock("../src/services/pendingAsks", () => ({ fetchPendingAsksByNode: fixture.requestAsks }));
vi.mock("../src/services/tasks", () => ({ fetchTasksOverview: fixture.readTasks }));
vi.mock("../src/app/appTask", () => ({ isTaskRequiringAttention: () => false }));

import { usePendingAsksStore } from "../src/hooks/usePendingAsksStore";
import { useWorkspaceBoard } from "../src/app/useWorkspaceBoard";
import type { SessionServiceEvent } from "../src/shared/sessionTypes";

function renderHook<T>(hook: () => T) {
  type Slot = { value?: unknown; deps?: unknown[]; cleanup?: () => void };
  const slots: Slot[] = [];
  let index = 0;
  let effects: (() => void)[] = [];
  const next = () => slots[index++] ?? (slots[index - 1] = {});
  const changed = (slot: Slot, deps: unknown[]) => !slot.deps || deps.some((v, i) => !Object.is(v, slot.deps?.[i]));
  fixture.hooks = {
    state(initial: unknown) {
      const slot = next();
      if (!("value" in slot)) slot.value = initial;
      return [slot.value, (value: unknown) => {
        slot.value = typeof value === "function" ? value(slot.value) : value;
      }];
    },
    ref(initial: unknown) {
      const slot = next();
      return slot.value ??= { current: initial };
    },
    memo(compute: () => unknown, deps: unknown[]) {
      const slot = next();
      if (changed(slot, deps)) slot.value = compute();
      slot.deps = deps;
      return slot.value;
    },
    effect(apply: () => (() => void) | undefined, deps: unknown[]) {
      const slot = next();
      if (changed(slot, deps)) effects.push(() => {
        slot.cleanup?.();
        slot.cleanup = apply();
      });
      slot.deps = deps;
    },
  };
  return () => {
    index = 0;
    effects = [];
    const result = hook();
    effects.forEach(effect => effect());
    return result;
  };
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("window", new EventTarget());
  fixture.nodes = ["a", "b", "c", "d", "e", "f"].map(id => ({ id, name: id }));
  fixture.user = "alice";
  fixture.requestAsks.mockReset();
  fixture.readTasks.mockReset();
  fixture.subscribe.mockReset().mockReturnValue(() => {});
});
afterEach(() => {
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("merges a slow approval burst into six opening reads and one dirty-node follow-up", async () => {
  const reads: Array<{ id: string; finish: (ask: string) => void }> = [];
  fixture.requestAsks.mockImplementation(([{ id }]) =>
    new Promise(resolve => {
      reads.push({ id, finish: ask => resolve([{ nodeId: id, ok: true, asks: [{ id: ask }] }]) });
    }));
  const render = renderHook(usePendingAsksStore);
  render();
  const emit = fixture.subscribe.mock.calls[0][0] as (event: SessionServiceEvent) => void;
  window.dispatchEvent(new Event("mindfs:nodes-changed"));
  emit({ type: "task.updated", payload: { _nodeId: "b" } });
  emit({ type: "pending_asks.changed", payload: { _nodeId: "b" } });
  await vi.advanceTimersByTimeAsync(250);
  expect(reads.map(read => read.id)).toEqual(["a", "b", "c", "d", "e", "f"]);
  reads[0].finish("a-1");
  reads[1].finish("b-1");
  await vi.advanceTimersByTimeAsync(0);
  expect(reads.map(read => read.id)).toEqual(["a", "b", "c", "d", "e", "f", "b"]);
  expect(render().asks.map(ask => ask.id)).toEqual(["a-1", "b-1"]);
  reads[6].finish("b-2");
  fixture.nodes = fixture.nodes.filter(node => node.id !== "a");
  window.dispatchEvent(new Event("mindfs:nodes-changed"));
  await vi.advanceTimersByTimeAsync(0);
  expect(render().asks.map(ask => ask.id)).toEqual(["b-2"]);
  fixture.user = "bob";
  expect(render().asks).toEqual([]);
  reads[2].finish("alice-c");
  await vi.advanceTimersByTimeAsync(0);
  expect(render().asks).toEqual([]);
});

it("retries only the failed workspace node and keeps its previous cards until recovery", async () => {
  fixture.nodes = fixture.nodes.slice(0, 2);
  const readRow = (id: string) => [{ root_id: "root", task: { id: "task-" + id, status: "running" } }];
  let fail = false;
  fixture.readTasks.mockImplementation(async (id: string) => {
    if (fail && id === "b") throw new Error("offline");
    return readRow(id);
  });
  const managedRootIds = ["root"];
  let token = 0;
  const render = renderHook(() => useWorkspaceBoard({
    enabled: true, refreshToken: token, managedRootIds,
    getNodeId: () => "a", fallbackNodeId: "a", getLiveTask: () => undefined,
    getRootDisplayName: () => "root", getNodeColor: () => null,
  }));
  const stabilize = async () => {
    render();
    await vi.advanceTimersByTimeAsync(0);
    return render();
  };
  expect((await stabilize()).projects).toHaveLength(2);
  fail = true;
  token++;
  const unavailable = await stabilize();
  expect(unavailable.projects).toHaveLength(2);
  expect(unavailable.unreachableNodes.map(node => node.id)).toEqual(["b"]);
  fail = false;
  await vi.advanceTimersByTimeAsync(5000);
  const recovered = await stabilize();
  expect(recovered.unreachableNodes).toEqual([]);
  expect(recovered.projects).toHaveLength(2);
  expect(fixture.readTasks.mock.calls.flat()).toEqual(["a", "b", "a", "b", "b"]);
});
