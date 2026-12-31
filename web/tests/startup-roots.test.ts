import { expect, test, vi } from "vitest";
import { useAppInit, type useAppInitParams } from "../src/app/useAppInit";
import { RootProgress, sessionRootsChanged, type RootLoadOptions } from "../src/app/startupRoots";

const windowFetch = vi.hoisted(() => vi.fn(async () => null));
vi.mock("../src/services/session", () => ({
  getSessionWindow: windowFetch, OPEN_SESSION_WINDOW_REUSE_MS: 2000, SESSION_WINDOW_SIZE: 50,
}));

vi.mock("react", async importOriginal => ({
  ...await importOriginal<typeof import("react")>(),
  useRef: (current: unknown) => ({ current }),
}));

async function startup(overrides: Record<string, unknown> = {}) {
  const progress = new RootProgress();
  const fast = { id: "docs", _nodeId: "fast" };
  const slow = { id: "docs", _nodeId: "slow" };
  let finish!: (dirs: typeof fast[]) => void;
  const all = new Promise<typeof fast[]>(resolve => { finish = resolve; });
  const select = vi.fn(async () => {});
  const publish = vi.fn();
  const loadGroups = vi.fn();
  const showBound = vi.fn(async () => {});
  const url = { node: "fast", root: "docs", session: "one", pluginQuery: {}, ...overrides };
  let cleanup!: () => void;
  const params = {
    didInitRef: { current: false }, bootstrapState: { phase: "ready" },
    bootstrapService: { start: async () => ({ phase: "ready" }) },
    loadManagedRootPayloads: (opts: RootLoadOptions) => {
      progress.observe(opts.onNode);
      return all;
    },
    currentRootIdRef: { current: null }, currentRootNodeIdRef: { current: null },
    loadLastRootId: () => null, loadLastRootNodeId: () => null,
    selectRootNode: vi.fn(), setCurrentRootId: vi.fn(), switchMainView: vi.fn(),
    handleSelectSessionRef: { current: select }, setPluginQuery: vi.fn(),
    readURLState: () => ({ ...url }), useEffect: (fn: () => () => void) => { cleanup = fn(); },
    managedRootByKeyRef: {}, managedRootByIdRef: {}, managedRootIdsRef: {},
    publishRootNodeMap: publish, setManagedRootIds: vi.fn(), setRootEntries: vi.fn(),
    mapManagedRootsToEntries: vi.fn(), multiProjectSessionsEnabled: true,
    loadMultiProjectSessionGroups: loadGroups,
    indexManagedRoots: () => ({ byKey: { "fast::docs": fast, "slow::docs": slow }, byId: {} }),
    reportError: (code: string, message: string) => { throw new Error(message); },
    showBoundSessionOrRootDir: showBound,
  };
  useAppInit(params as unknown as useAppInitParams);
  await Promise.resolve();
  return { progress, fast, slow, finish, select, publish, loadGroups, showBound, url, cancel: () => cleanup() };
}

test("verified session opens before slow peer, with one final publication and no selection replay", async () => {
  const run = await startup();
  run.progress.report("fast", [run.slow]);
  expect(run.select).not.toHaveBeenCalled();
  expect(windowFetch).not.toHaveBeenCalled();
  run.progress.report("fast", [run.fast]);
  expect(windowFetch).toHaveBeenCalledWith("docs", "one", { openReader: "warm", nodeId: "fast", latest: 50, reuseWithinMs: 2000 });
  expect(run.select).toHaveBeenCalledWith(expect.objectContaining({ _nodeId: "fast", key: "one" }),
    { preserveMainView: true, urlNode: "fast", preserveTaskSelection: false });
  expect(run.publish).not.toHaveBeenCalled();
  run.url.session = "two";
  run.finish([run.fast, run.slow]);
  await Promise.resolve();
  expect(run.publish).toHaveBeenCalledTimes(1);
  expect(run.loadGroups).toHaveBeenCalledTimes(1);
  expect(run.select).toHaveBeenCalledTimes(1);
});

test("default workspace presents the preferred node before a slow peer", async () => {
  const run = await startup({ node: "fast", root: "docs", session: "" });
  run.progress.report("fast", [run.fast]);
  expect(run.showBound).toHaveBeenCalledWith("docs", { pluginQuery: {}, loadSessionsOnRestore: true });
  expect(run.publish).toHaveBeenCalledTimes(1);
  expect(run.url.session).toBe("");
  run.finish([run.fast, run.slow]);
  await Promise.resolve();
  expect(run.showBound).toHaveBeenCalledTimes(1);
  expect(run.loadGroups).toHaveBeenCalledTimes(1);
});

test("navigation or unmount prevents late selection", async () => {
  for (const cancel of [true, false]) {
    const run = await startup();
    if (cancel) run.cancel();
    else run.url.session = "two";
    run.progress.report("fast", [run.fast]);
    run.finish([run.fast, run.slow]);
    await Promise.resolve();
    expect(run.select).not.toHaveBeenCalled();
  }
});

test("joined boot observes resolved nodes and only session metadata changes invalidate lists", () => {
  const progress = new RootProgress();
  const roots = [{ id: "r", root_path: "/r" }];
  progress.report("a", roots);
  const onNode = vi.fn();
  progress.observe(onNode);
  expect(onNode).toHaveBeenCalledWith("a", roots);
  const before = { "a::r": roots[0] };
  expect(sessionRootsChanged(before, { "a::r": { ...roots[0], mtime: "new" } })).toBe(false);
  expect(sessionRootsChanged(before, { "a::r": { ...roots[0], root_path: "/other" } })).toBe(true);
  expect(sessionRootsChanged(before, { "b::r": roots[0] })).toBe(true);
});

test("restoring a chat behind a task notification keeps the detail panel selected", async () => {
  const run = await startup();
  Object.assign(run.url, { task: "task_5023faed6bce833d", taskRoot: "mindfs", taskNode: "other" });
  run.progress.report("fast", [run.fast]);
  expect(run.select).toHaveBeenCalledWith(expect.objectContaining({ key: "one" }),
    expect.objectContaining({ preserveTaskSelection: true }));
  run.finish([run.fast, run.slow]);
});
