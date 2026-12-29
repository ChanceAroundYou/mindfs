import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useAppBootstrapEffects } from "../src/app/useAppBootstrapEffects";
import { createRenderEntries } from "../src/components/file/fileTreeEntries";
import { useRelatedFileStats } from "../src/hooks/useRelatedFileStats";
import { useGitData } from "../src/app/useGitData";
import { createRealtimeWsFileChangedHandlers } from "../src/app/realtimeWsFileChangedHandlers";

const h = vi.hoisted(() => ({
  stats: vi.fn(), status: vi.fn(), history: vi.fn(), cached: vi.fn(), clear: vi.fn(), diff: vi.fn(),
  cells: [] as any[], index: 0, node: "fn",
}));
vi.mock("react", () => ({
  useMemo: (fn: () => unknown) => fn(),
  useEffect: (fn: () => unknown) => fn(),
  useCallback: (fn: unknown) => fn,
  useRef: (current: unknown) => h.cells[h.index++] ??= { current },
  useState(initial: unknown) {
    const cell = h.cells[h.index++] ??= { value: typeof initial === "function" ? initial() : initial };
    return [cell.value, (next: unknown) => { cell.value = typeof next === "function" ? next(cell.value) : next; }];
  },
}));
vi.mock("../src/app/appStorage", () => ({
  GIT_HISTORY_EXPANDED_STORAGE_KEY: "", GIT_STATUS_EXPANDED_STORAGE_KEY: "",
  loadBooleanRecord: () => ({}), loadStringBooleanRecord: () => ({}),
}));
vi.mock("../src/services/git", () => ({
  fetchRelatedFileStatsBatch: h.stats, fetchGitStatus: h.status, fetchGitHistory: h.history, getCachedGitHistoryHead: h.cached,
  clearGitHistoryCache: h.clear, getCachedGitHistory: vi.fn(), fetchGitDiff: h.diff,
  buildGitDiffCacheSignature: () => "signature",
}));
vi.mock("../src/services/file", () => ({ invalidateFileCache: vi.fn() }));
vi.mock("../src/services/session", () => ({ sessionService: { connect: vi.fn() } }));
vi.mock("../src/services/net/bootstrap", () => ({ bootstrapService: { subscribe: vi.fn() } }));
vi.mock("../src/app/appMisc", () => ({ APP_DOCUMENT_TITLE: "" }));

const currentRootIdRef = { current: "docs" };
const getNodeIdForRoot = () => h.node;
const scopedRootKey = (root: string) => h.node + "::" + root;
const history = (hash: string) => ({ available: true, items: [{ hash }], has_more: true });
const status = (path: string) => ({ available: true, items: [{ path }] });

beforeEach(() => {
  vi.clearAllMocks();
  vi.stubGlobal("document", {});
  h.index = 0;
  h.node = "fn";
  h.cells = [];
  h.cached.mockReset();
  h.status.mockReset().mockResolvedValue(status("file"));
  h.history.mockReset().mockResolvedValue(history("head"));
  h.diff.mockReset().mockResolvedValue({ path: "file" });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

function render() {
  h.index = 0;
  return useGitData({ currentRootId: "docs", currentRootIdRef, getNodeIdForRoot, scopedRootKey, isGitRepo: () => true });
}

it.each([
  ["files", true, "fn", true, 0, 0],
  ["worktrees", true, "fn", true, 0, 0],
  ["git", false, "fn", true, 0, 0],
  ["related", false, "fn", true, 0, 0],
  ["git", true, "pc", true, 0, 0],
  ["git", true, "fn", false, 0, 0],
  ["git", true, "fn", true, 1, 1],
  ["related", true, "fn", true, 1, 0],
] as const)("on %s open=%s expanded=%s repo=%s loads status %i and history %i", (tab, left, expanded, repo, s, g) => {
  const git = render();
  useAppBootstrapEffects({
    ...git, currentRootId: "docs", currentRootNodeId: "fn", getNodeIdForRoot, scopedRootKey,
    isLeftOpen: left, expanded: [expanded + "::docs"], projectTreeTab: tab, currentRootIsGitRepo: repo,
    setGitDiff: vi.fn(), pluginsLoadedByRootRef: { current: {} }, ensurePluginsLoaded: vi.fn(async () => {}),
    setBootstrapState: vi.fn(), setSessionListMode: vi.fn(), setExternalSessions: vi.fn(), setExternalSelectedKey: vi.fn(),
  });
  expect(h.status).toHaveBeenCalledTimes(s);
  expect(h.history).toHaveBeenCalledTimes(g);
});

it("keeps a delayed status and its loading state attached to the requesting node", async () => {
  let finish!: () => void;
  h.status.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve(status("fn")); }));
  const first = render().refreshGitStatus("docs");
  h.node = "pc";
  h.status.mockResolvedValue(status("pc"));
  await render().refreshGitStatus("docs");
  finish();
  await first;
  expect(render().gitStatus).toEqual(status("pc"));
  expect(render().gitStatusByRoot).toEqual({ "fn::docs": status("fn"), "pc::docs": status("pc") });
  expect(render().gitStatusLoadingByRoot).toEqual({ "fn::docs": false, "pc::docs": false });
});

it("does not redirect a delayed incremental history refresh or its cache invalidation", async () => {
  let finish!: () => void;
  h.cached.mockReturnValueOnce(history("fn-head"));
  h.history.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve(history("new")); }));
  const first = render().refreshGitHistory("docs", { waitForIncremental: true });
  h.node = "pc";
  h.history.mockResolvedValueOnce(history("pc")).mockResolvedValueOnce(history("fn"));
  await render().refreshGitHistory("docs");
  finish();
  await first;
  expect(h.clear).toHaveBeenCalledWith("docs", "fn");
  expect(h.history.mock.calls.map(([, opts]) => opts.nodeId)).toEqual(["fn", "pc", "fn"]);
  expect(render().gitHistory).toEqual(history("pc"));
  expect(render().gitHistoryByRoot).toEqual({ "fn::docs": history("fn"), "pc::docs": history("pc") });
});

function fileEvents(gitPanelVisible = false, gitDiff: any = null) {
  const refreshTreeDir = vi.fn(), setGitDiff = vi.fn();
  const handlers = createRealtimeWsFileChangedHandlers({
    refs: { currentRootIdRef, fileRef: {}, invalidTreeCacheKeysRef: { current: new Set() }, selectedDirRef: {} },
    setters: { setGitDiff }, values: { gitPanelVisible, gitDiff, treeCacheKey: () => "tree" },
    actions: { refreshGitStatus: h.status, refreshTreeDir, getNodeIdForRoot },
  } as any);
  return { ...handlers, refreshTreeDir, setGitDiff };
}

it("does not run status for file events during chat, preserving tree invalidation and refresh", () => {
  const ws = fileEvents();
  ws.handleFileChanged({ root_id: "docs", path: "file" });
  expect(ws.refreshTreeDir).toHaveBeenCalledWith("docs", ".", true);
  expect(h.status).not.toHaveBeenCalled();
});

it("refreshes only the visible project's Git panel", () => {
  const ws = fileEvents(true);
  ws.handleFileChangedBatch({ root_id: "other", paths: ["file"] });
  ws.handleFileChangedBatch({ root_id: "docs", paths: ["file"] });
  expect(h.status).toHaveBeenCalledTimes(1);
  expect(h.status).toHaveBeenCalledWith("docs");
});

it("allows a visible diff to refresh with the sidebar closed, only for its file", async () => {
  const ws = fileEvents(false, { path: "file" });
  ws.handleFileChanged({ root_id: "docs", path: "other" });
  ws.handleFileChanged({ root_id: "docs", path: "file" });
  await Promise.resolve();
  expect(h.status).toHaveBeenCalledTimes(1);
  expect(h.diff).toHaveBeenCalledWith("docs", "file", { nodeId: "fn", cacheSignature: "signature" });
});

it.each(["git", "related"])("renders active %s data only once when another node expands the same root ID", tab => {
  const panel = vi.fn();
  const renderEntries = createRenderEntries({
    expandedSet: new Set(["fn::docs", "pc::docs"]), rootId: "docs", rootNodeId: "fn",
    t: (s: string) => s, projectTreeTab: tab, fileMetas: {}, childrenByPath: {}, rootSessionIndicators: {},
    childKeyFor: () => "", visibleEntries: (rows: any) => rows, sortDirectoryEntries: (rows: any) => rows,
    scopeKey: (node: string, id: string) => node + "::" + id, DirectoryIconSlot: () => null,
    creatingRootName: null, renderRootExtraContent: panel, renderRootRelatedContent: panel,
  });
  renderEntries(["fn", "pc"].map(_nodeId => ({ path: "docs", name: "docs", _nodeId, is_dir: true, is_root: true })), 0, "");
  expect(panel).toHaveBeenCalledTimes(1);
});

it("keeps file badges scoped by node even when both repositories have identical paths", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("window", { setTimeout, clearTimeout });
  h.stats.mockResolvedValue({ file: { additions: 99 } });
  const badges = (node: string) => {
    h.index = 0;
    return useRelatedFileStats("docs", [{ path: "file", head: "same-head" }], "", node);
  };
  badges("fn");
  await vi.advanceTimersByTimeAsync(350);
  expect(badges("fn")).toEqual({ file: { additions: 99 } });
  expect(badges("pc")).toEqual({});
});

it("does not apply a pending diff after moving to a same-name project on another node", async () => {
  const ws = fileEvents(true, { path: "file" });
  ws.handleFileChanged({ root_id: "docs", path: "file" });
  await Promise.resolve();
  h.node = "pc";
  await Promise.resolve();
  expect(ws.setGitDiff).not.toHaveBeenCalled();
});
