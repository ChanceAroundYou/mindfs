import { beforeEach, expect, it, vi } from "vitest";
import { useProjectLifecycle } from "../src/app/useProjectLifecycle";

// 在事件之间重渲染，保留同一轮处理函数所捕获的旧 state，复现节点切换的首个请求。
const h = vi.hoisted(() => ({
  cells: [] as any[], index: 0, active: "pc", request: vi.fn(), prompt: vi.fn(), createWorktree: vi.fn(),
}));
vi.mock("react", async importOriginal => ({
  ...await importOriginal<typeof import("react")>(),
  useCallback: (fn: unknown) => fn,
  useEffect: () => {},
  useRef: (current: unknown) => h.cells[h.index++] ??= { current },
  useState(initial: unknown) {
    const cell = h.cells[h.index++] ??= { value: typeof initial === "function" ? initial() : initial };
    return [cell.value, (next: unknown) => { cell.value = typeof next === "function" ? next(cell.value) : next; }];
  },
}));
vi.mock("../src/services/net/nodeRegistry", () => ({
  getActiveNode: () => ({ id: h.active }), getSelfNodeId: () => "self",
}));
vi.mock("../src/services/net/base", () => ({
  appURL: (path: string, params: URLSearchParams, node: string) => ({ node, path, dir: params?.get("path") }),
  appPath: (path: string, node: string) => ({ node, path }),
}));
vi.mock("../src/services/net/api", () => ({ protectedJSON: h.request, ProtectedAPIError: Error }));
vi.mock("../src/services/net/error", () => ({ reportError: vi.fn() }));
vi.mock("../src/services/dialog", () => ({ promptDialog: h.prompt }));
vi.mock("../src/services/git", () => ({ createGitWorktree: h.createWorktree, fetchGitWorktrees: vi.fn() }));
vi.mock("../src/app/appMisc", () => ({ managedDirAddErrorMessage: (error: Error) => error.message }));
vi.mock("../src/hooks/useBranchLoader", () => ({ useBranchLoader: () => ({ load: vi.fn(), reset: vi.fn() }) }));
vi.mock("../src/components/file/ProjectAddPopover", () => ({ ProjectAddLifecycleOverlay: () => null }));
vi.mock("../src/components/file/WorktreeLifecycleOverlays", () => ({ WorktreeLifecycleOverlays: () => null }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({ t: (key: string) => key }) }));

const fnRoot = { id: "review", root_path: "/work/projects/AIS/review", _nodeId: "fn" };
const pcRoot = { id: "review", root_path: "C:\\projects\\review", _nodeId: "pc" };
const openManagedDir = vi.fn();
const refreshManagedRoots = vi.fn();

function render(root = "review", bare = fnRoot) {
  h.index = 0;
  const params = {
    currentRootId: root, currentRootIdRef: { current: root }, getNodeIdForRoot: () => "fn",
    managedRootIdsRef: { current: new Set<string>() }, managedRootByIdRef: { current: { review: bare } },
    managedRootByKeyRef: { current: { "fn::review": fnRoot, "pc::review": pcRoot } },
    findManagedRootByPath: vi.fn(), refreshManagedRoots, openManagedDir,
  };
  return useProjectLifecycle(params);
}

beforeEach(() => {
  vi.clearAllMocks();
  h.cells = [];
  h.active = "pc";
  h.request.mockReset().mockResolvedValue({ path: "/work/projects/AIS" });
  render(); // 应用启动在 PC，随后进入 fn 项目，生命周期 hook 不会重挂载。
});

it.each(["handleOpenLocalProjectAdd", "handleOpenBlankProjectLocation", "handleOpenGitHubProjectAdd", "handleOpenWorktreeLocation"] as const)(
  "%s routes the first browse and selection to the current project's node", async action => {
    h.active = "fn";
    render()[action]();
    await Promise.resolve();
    expect(render().projectAddNodeId).toBe("fn");
    expect(h.request.mock.calls[0][0]).toEqual({ node: "fn", path: "/api/local_dirs", dir: "/work/projects/AIS" });
  },
);

it("looks up the path by node even when a same-name alias and the last active node still point to PC", () => {
  render("review", pcRoot).handleOpenLocalProjectAdd();
  expect(h.request.mock.calls[0][0]).toEqual({ node: "fn", path: "/api/local_dirs", dir: "/work/projects/AIS" });
});

it("opens the active node default directory without a selected root", () => {
  h.active = "fn";
  render("").handleOpenLocalProjectAdd();
  expect(h.request.mock.calls[0][0]).toEqual({ node: "fn", path: "/api/local_dirs", dir: undefined });
});

it.each(["error", "success"])("ignores stale directory %s after switching nodes", async result => {
  let finish!: () => void;
  h.request.mockImplementationOnce(() => new Promise((resolve, reject) => {
    finish = () => result === "error" ? reject(new Error("old directory")) : resolve({ path: "C:\\old" });
  }));
  const old = render().loadLocalDirs("C:\\old", "pc");
  await render().loadLocalDirs("/work/projects/AIS", "fn");
  finish();
  await old;
  expect(render().localDirState).toMatchObject({ path: "/work/projects/AIS", error: "", loading: false });
});

it("submits and opens a project on the chosen node without reloading the closed picker", async () => {
  h.active = "fn";
  h.request.mockResolvedValueOnce({ path: "/work/projects/AIS", items: [{ name: "docs", path: "/work/projects/AIS/docs" }] });
  render().handleOpenLocalProjectAdd();
  await Promise.resolve();
  render().handleLocalDirSelect("/work/projects/AIS/docs");
  h.active = "pc";
  h.request.mockResolvedValueOnce({ id: "docs" });
  await render().handleLocalDirAdd();
  expect(h.request.mock.calls[1][0]).toEqual({ node: "fn", path: "/api/dirs" });
  expect(openManagedDir).toHaveBeenCalledWith({ path: "docs", root: "docs", isRoot: true, nodeId: "fn" });
  expect(h.request).toHaveBeenCalledTimes(2);
});

it("honors the explicit node change through navigation, new folder, submit and open", async () => {
  h.active = "fn";
  render().handleOpenLocalProjectAdd();
  await Promise.resolve();
  h.request.mockResolvedValueOnce({ path: "C:\\projects" });
  render().projectAddOverlay!.props.onSelectedNodeChange("pc");
  expect(render().localDirState).toMatchObject({ path: "", parent: "", items: [], selectedPath: "", loading: true });
  await Promise.resolve();
  expect(render().projectAddNodeId).toBe("pc");
  h.request.mockResolvedValueOnce({ path: "C:\\projects\\AIS" });
  render().projectAddOverlay!.props.onLocalNavigate("C:\\projects\\AIS");
  await Promise.resolve();
  h.prompt.mockResolvedValueOnce("docs");
  h.request.mockResolvedValueOnce({ path: "C:\\projects\\AIS\\docs" });
  render().projectAddOverlay!.props.onCreateFolder();
  await Promise.resolve();
  await Promise.resolve();
  expect(render().localDirState.selectedPath).toBe("C:\\projects\\AIS\\docs");
  h.request.mockResolvedValueOnce({ id: "docs" });
  await render().handleLocalDirAdd();
  expect(h.request.mock.calls.map(([req]) => req.node)).toEqual(["fn", "pc", "pc", "pc", "pc"]);
  expect(openManagedDir).toHaveBeenCalledWith({ path: "docs", root: "docs", isRoot: true, nodeId: "pc" });
});

it("keeps a delayed folder creation from becoming selected on the next node", async () => {
  render().handleOpenLocalProjectAdd();
  await Promise.resolve();
  let finish!: () => void;
  h.prompt.mockResolvedValueOnce("docs");
  h.request.mockImplementationOnce(() => new Promise(resolve => {
    finish = () => resolve({ path: "/work/projects/AIS/docs" });
  }));
  render().projectAddOverlay!.props.onCreateFolder();
  await Promise.resolve();
  h.request.mockResolvedValueOnce({ path: "C:\\projects" });
  await render().loadLocalDirs("", "pc");
  finish();
  await Promise.resolve();
  expect(render().localDirState).toMatchObject({ path: "C:\\projects", selectedPath: "", items: [] });
});

it("refreshes roots without hijacking the next picker when add finishes late", async () => {
  h.request.mockResolvedValueOnce({ path: "/work/projects", items: [{ name: "docs", path: "/work/projects/docs" }] });
  render().handleOpenLocalProjectAdd();
  await Promise.resolve();
  render().handleLocalDirSelect("/work/projects/docs");
  let finish!: () => void;
  h.request.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve({ id: "docs" }); }));
  const pendingAdd = render().handleLocalDirAdd();
  h.request.mockResolvedValueOnce({ path: "C:\\projects" });
  await render().loadLocalDirs("", "pc");
  finish();
  await pendingAdd;
  expect(refreshManagedRoots).toHaveBeenCalledTimes(1);
  expect(openManagedDir).not.toHaveBeenCalled();
  expect(render().projectAddMode).toBe("local");
  expect(render().localDirState).toMatchObject({ path: "C:\\projects", selectedPath: "", adding: false });
});

it("creates and opens blank projects on the same node as the parent path", async () => {
  render().handleOpenBlankProjectLocation();
  await Promise.resolve();
  await render().handleLocalDirAdd();
  h.request.mockResolvedValueOnce({ id: "new-root" });
  await render().handleCreateRootSubmit();
  expect(h.request.mock.calls[1][0]).toEqual({ node: "fn", path: "/api/dirs" });
  expect(openManagedDir).toHaveBeenCalledWith(expect.objectContaining({ nodeId: "fn" }));
});

it("routes the parent path and worktree creation to the repository owner", async () => {
  render().handleOpenWorktreeLocation();
  await Promise.resolve();
  await render().handleLocalDirAdd();
  h.createWorktree.mockResolvedValueOnce({ id: "review-worktree" });
  await render().handleCreateRootSubmit();
  expect(h.createWorktree).toHaveBeenCalledWith(expect.objectContaining({ rootId: "review", nodeId: "fn", parentPath: "/work/projects/AIS" }));
  expect(openManagedDir).toHaveBeenCalledWith(expect.objectContaining({ nodeId: "fn" }));
});
