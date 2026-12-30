import { beforeEach, expect, it, vi } from "vitest";
import { useSessionSelection } from "../src/app/useSessionSelection";
import { beginWindowSelection, fetchSessionWindow, windowSelection } from "../src/services/session/sessionWindowFetch";

const io = vi.hoisted(() => ({ read: vi.fn(), paint: vi.fn(), cache: vi.fn() }));
vi.mock("react", () => ({ useCallback: (fn: unknown) => fn }));
vi.mock("../src/app/appMisc", () => ({ waitForNextPaint: io.paint }));
vi.mock("../src/app/appSession", () => ({ toSessionItem: (_root: string, value: unknown) => value }));
vi.mock("../src/app/appPath", () => ({ buildDirectorySelectionKey: vi.fn() }));
vi.mock("../src/shared/unreadCompleted", () => ({ unreadCompletedRemove: vi.fn(), unreadKey: vi.fn() }));
vi.mock("../src/services/net/replyPoller", () => ({
  dismissNativeReplyNotification: vi.fn(), setNativeReplyViewing: vi.fn(),
}));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => ({ id: "u" }) }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => undefined }));
vi.mock("../src/services/net/base", () => ({
  appURL: (path: string, params: URLSearchParams, node: string) => node + path + "?" + params,
}));
vi.mock("../src/services/net/api", () => ({ protectedJSON: io.read }));
vi.mock("../src/services/session", async () => ({
  getSessionWindow: (await import("../src/services/session/sessionWindowFetch")).fetchSessionWindow,
  sessionService: { markCompletionRead: vi.fn() }, getCachedSession: io.cache,
  SESSION_WINDOW_SIZE: 8, OPEN_SESSION_WINDOW_REUSE_MS: 2000,
}));

const options = { latest: 8, nodeId: "fn", reuseWithinMs: 2000 };
function fixture() {
  const restoreActiveSession = vi.fn(async (root, key, nodeId) => {
    const result = await fetchSessionWindow(root, key, { ...options, nodeId, openReader: "restore" });
    return result?.session;
  });
  const { handleSelectSession } = useSessionSelection({
    currentRootIdRef: { current: "other" }, currentRootNodeIdRef: { current: "pc" },
    sessionCacheRef: { current: {} }, selectedSessionByRootRef: { current: {} },
    loadedSessionRef: { current: {} }, boundSessionByRootRef: { current: {} },
    rootSessionKey: () => "fn::r::s", scopedRootKey: () => "fn::r",
    setSelectedKanbanTaskId: vi.fn(), setCurrentRootId: vi.fn(), selectRootNode: vi.fn(),
    getNodeIdForRoot: () => undefined, setBoundSessionForRoot: vi.fn(), setDrawerSessionForRoot: vi.fn(),
    setSelectedDir: vi.fn(), setSelectedDirKey: vi.fn(), switchMainView: vi.fn(),
    resolvePendingForSession: () => false, replaceURLState: vi.fn(), setSelectedSessionLoading: vi.fn(),
    setSelectedSession: vi.fn(), setInteractionMode: vi.fn(), setDrawerOpenForRoot: vi.fn(),
    clearSessionStale: vi.fn(), restoreActiveSession,
  } as any);
  return { handleSelectSession, restoreActiveSession };
}

const item = { root_id: "r", key: "s", _nodeId: "fn" };
beforeEach(() => {
  vi.clearAllMocks();
  io.read.mockResolvedValue({ session: { key: "s" }, window_meta: { maxSeq: 1 } });
});

it("starts the selected node's window before paint or IndexedDB, then shares it with viewer and restore", async () => {
  const { handleSelectSession, restoreActiveSession } = fixture();
  const paint = Promise.withResolvers<void>();
  io.paint.mockReturnValueOnce(paint.promise);
  const opening = handleSelectSession(item);
  expect(io.read).toHaveBeenCalledWith("fn/api/sessions/s?root=r&latest=8");
  expect(io.cache).not.toHaveBeenCalled();
  const viewer = await fetchSessionWindow("r", "s", { ...options, openReader: "viewer" });
  expect(viewer?.session.key).toBe("s");
  paint.resolve();
  await opening;
  expect(restoreActiveSession).toHaveBeenCalledWith("r", "s", "fn");
  expect(io.read).toHaveBeenCalledTimes(1);
});

it("keeps the startup selection and its existing read", async () => {
  const { handleSelectSession } = fixture();
  const startup = beginWindowSelection("r", "s", "fn");
  await fetchSessionWindow("r", "s", { ...options, openReader: "warm" });
  await handleSelectSession({ ...item, _startupOpen: startup });
  expect(windowSelection("r", "s", "fn")).toBe(startup);
  expect(io.read).toHaveBeenCalledTimes(1);
});

it("does not prefetch drafts or sessions without a known node", async () => {
  const { handleSelectSession } = fixture();
  const pending = handleSelectSession({ ...item, key: "pending-1" });
  const unknown = handleSelectSession({ ...item, _nodeId: "" });
  expect(io.read).not.toHaveBeenCalled();
  beginWindowSelection("other", "s", "pc");
  await Promise.all([pending, unknown]);
});

it("never opens a notification receipt as a session, even from stale history", async () => {
  const { handleSelectSession, restoreActiveSession } = fixture();
  await handleSelectSession({ ...item, key: "task:task_5023faed6bce833d" });
  expect(io.read).not.toHaveBeenCalled();
  expect(io.cache).not.toHaveBeenCalled();
  expect(restoreActiveSession).not.toHaveBeenCalled();
});
