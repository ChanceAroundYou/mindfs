import { expect, it, vi } from "vitest";
const m = vi.hoisted(() => ({ remove: vi.fn(), del: vi.fn(), lists: vi.fn(), archive: vi.fn(), error: vi.fn() }));
vi.mock("react", () => ({ useCallback: (fn: unknown) => fn, useMemo: (fn: () => unknown) => fn() }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({ t: (key: string) => key }) }));
vi.mock("../src/services/dialog", () => ({ confirmDialog: async () => true }));
vi.mock("../src/services/net/error", () => ({ reportError: m.error }));
vi.mock("../src/services/session", () => ({ deleteCachedSession: m.del, deleteCachedSessionLists: m.lists, sessionService: { deleteSession: m.remove, setSessionArchived: m.archive } }));
vi.mock("../src/app/useMultiProjectSessions", () => ({ currentAccountKey: () => "account" }));
vi.mock("../src/services/session/sessionWindowFetch", () => ({ clearSessionWindowCache: vi.fn() }));
vi.mock("../src/shared/unreadCompleted", () => ({ unreadCompletedRemove: vi.fn(), unreadKey: (...parts: string[]) => parts.join(":") }));
import { useSessionArchive } from "../src/app/useSessionArchive";
const row = (node: string, key: string, parent?: string) => ({ key, session_key: key, root_id: "root", _nodeId: node, parent_session_key: parent });
function setup() {
  let rows = [row("a", "same"), row("a", "child", "same"), row("b", "same"), row("b", "child", "same")];
  let search = [...rows];
  let groups = ["a", "b"].map(node => ({ rootId: "root", _nodeId: node, totalCount: 1, sessions: rows.filter(x => x._nodeId === node) }));
  let archived = groups.map(g => ({ ...g, sessions: [...g.sessions] }));
  const ref = (current: any = {}) => ({ current });
  const cache = { "a::root::same": {}, "a::root::child": {}, "b::root::same": {} };
  const p: any = { sessionListLoadSeqRef: ref(0), sessionListAbortRef: ref(null), currentRootIdRef: ref("root"), getNodeIdForRoot: () => "b", sessionsRef: ref(rows), multiProjectSessionGroupsRef: ref(groups), sessionCacheRef: ref(cache), loadedSessionRef: ref(), loadingSessionRef: ref(), pendingBySessionRef: ref(), cancelRequestedBySessionRef: ref(), staleSessionKeysRef: ref(new Set()), boundSessionByRootRef: ref(), selectedSessionByRootRef: ref(), drawerSessionByRootRef: ref(), selectedSessionRef: ref(row("b", "same")), fileRef: ref(null), fileCursorRef: ref(0), sessionWrites: { removeItems: (fn: any) => { rows = rows.filter(x => !fn(x)); } }, setSessionSearchResults: (fn: any) => { search = fn(search); }, setMultiProjectSessionGroups: (fn: any) => { groups = fn(groups); }, setArchivedGroups: (fn: any) => { archived = fn(archived); }, setSelectedSession: vi.fn(), setSelectedSessionLoading: vi.fn(), replaceURLState: vi.fn(), setDrawerSessionForRoot: vi.fn(), setDrawerOpenForRoot: vi.fn(), resetSessionLockForRoot: vi.fn(), setMultiProjectSessionPending: vi.fn(), bumpCacheVersion: vi.fn(), invalidateMultiProjectNode: vi.fn() };
  return { hook: useSessionArchive(p), p, cache, state: () => ({ rows, search, groups, archived }) };
}
it("invalidates the requested node subtree across views and IDB", async () => {
  m.remove.mockResolvedValue("missing"); const x = setup();
  await x.hook.handleDeleteSession(row("a", "same") as any, { confirm: false });
  expect(x.state().rows).toEqual([row("b", "same"), row("b", "child", "same")]);
  expect(x.state().search).toEqual(x.state().rows);
  expect(x.state().groups.map(g => g._nodeId)).toEqual(["b"]);
  expect(x.state().archived.find(g => g._nodeId === "b")?.sessions).toHaveLength(2);
  expect(x.cache).toEqual({ "b::root::same": {} });
  expect(m.del).toHaveBeenCalledWith("root", "same", "a");
  expect(m.lists).toHaveBeenCalledWith("root", "a");
  expect(x.p.setSelectedSession).not.toHaveBeenCalled();
  expect(x.p.invalidateMultiProjectNode).toHaveBeenCalledWith("a");
});
it("keeps rows on generic failure and reports missing archive as failure", async () => {
  m.remove.mockResolvedValue(false); m.archive.mockResolvedValue("missing"); const x = setup();
  await x.hook.handleDeleteSession(row("a", "same") as any, { confirm: false });
  expect(x.state().rows).toHaveLength(4);
  expect(await x.hook.handleArchiveSession(row("a", "same") as any, true)).toBe(false);
  expect(x.state().rows).toHaveLength(2);
  expect(m.error).toHaveBeenCalledWith("session.not_found", "error.session.notFound");
});
