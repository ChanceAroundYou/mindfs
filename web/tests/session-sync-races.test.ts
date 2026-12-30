import { beforeEach, expect, it, vi } from "vitest";

const io = vi.hoisted(() => ({ read: vi.fn(), ready: vi.fn(), sync: vi.fn() }));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => ({id:"u"}) }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "node" }));
vi.mock("../src/services/net/base", () => ({ appURL: (path:string) => path }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: io.read }));
vi.mock("../src/services/session", async () => ({
  getSessionWindow: (await import("../src/services/session/sessionWindowFetch")).fetchSessionWindow,
  composeLoadedExchanges: (await import("../src/services/session/sessionExchangeMerge")).composeLoadedExchanges,
  sessionService: { markSessionReady: io.ready, getSession: io.sync, syncExternalSession:io.sync }, syncSession: (...args:any[])=>import("../src/services/session/sessionWindow").then(m=>m.syncSession(...args)), isTransientExchange:(await import("../src/services/session/sessionExchangeMerge")).isTransientExchange,
  OPEN_SESSION_WINDOW_REUSE_MS:2000, SESSION_WINDOW_SIZE:8,
  setWindowedView:vi.fn(), clearWindowedView:vi.fn(),
}));
vi.mock("react", () => ({ useCallback: (fn:any) => fn }));
vi.mock("../src/app/appMisc", () => ({ useResponsive: () => ({isMobile:true}) }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({t:(key:string)=>key}) }));
vi.mock("../src/app/useSessionSelection", () => ({ useSessionSelection: () => ({}) }));
vi.mock("../src/app/useSessionListLoading", () => ({ useSessionListLoading: () => ({}) }));

import { useSessionLifecycle } from "../src/app/useSessionLifecycle";
import { beginWindowSelection } from "../src/services/session/sessionWindowFetch";

const response=(text:string)=>({session:{key:"s",pending:true,exchanges:[{seq:601,role:"user",content:text}]},window_meta:{maxSeq:601}});
beforeEach(() => {
  vi.clearAllMocks();
  delete failures["r::s"];
  io.ready.mockResolvedValue(true);
});
function fixture(){
  beginWindowSelection("r","s","node");
  const cache:Record<string,any>={};
  const invalidate = vi.fn();
  const {restoreActiveSession}=useSessionLifecycle({
    invalidateSessionRef:{current:invalidate}, sessionCacheRef:{current:cache}, rootSessionKey:()=>"r::s",anchorSeqRef:{current:0},
    sessionCacheAccessRef:{current:{}},loadingSessionRef:{current:{}},sessionLoadFailureRef:{current:failures},
    clearLocalPendingForSession:vi.fn(),resolvePendingForSession:()=>true,enforceSessionCacheBound:vi.fn(),bumpCacheVersion:vi.fn(),
  } as any);
  return {cache, invalidate, open:()=>restoreActiveSession("r","s","node")};
}
const failures:any={};
const local=vi.hoisted(()=>({base:vi.fn(),error:vi.fn(),refresh:vi.fn()}));
vi.mock("../src/services/session/sessionCacheStore",()=>({getCachedSession:local.base,saveCachedSession:vi.fn(),cloneSession:(x:any)=>x}));
vi.mock("../src/services/session/sessionWindowRefresh",()=>({notifySessionWindowRefresh:local.refresh}));
vi.mock("../src/services/net/error",()=>({reportError:local.error}));
vi.mock("../src/app/appSession",()=>({toSessionItem:()=>null}));
vi.mock("../src/services/session/sessionListMerge",()=>({mergeSessionItems:vi.fn()}));
import {useSessionSyncAction} from "../src/app/useSessionSyncAction";
it.each([404, 503])("records a %i when both reads fail", async status => {
  const { open } = fixture();
  io.read.mockResolvedValue(null);
  io.sync.mockRejectedValue(Object.assign(new Error("unavailable"), { status }));
  local.base.mockResolvedValue(null);
  expect(await open()).toBeNull();
  expect(failures["r::s"].status).toBe(status);
  expect(io.ready).not.toHaveBeenCalled();
});

it.each([false, true])("invalidates explicit missing detail with cached base=%s", async cached => {
  const { open, invalidate } = fixture();
  io.read.mockResolvedValue(null);
  io.sync.mockRejectedValue(Object.assign(new Error("missing"), { status: 404, payload: { error: "session not found" } }));
  local.base.mockResolvedValue(cached ? response("old").session : null);
  expect(await open()).toBeNull();
  expect(invalidate).toHaveBeenCalledWith("r", "s", "node");
  expect(io.ready).not.toHaveBeenCalled();
});

it("does not let an offline cache clear a live tool or mark the session loaded", async () => {
  const { open, cache } = fixture();
  io.read.mockResolvedValue(null);
  io.sync.mockResolvedValue(null);
  local.base.mockResolvedValue({ ...response("old").session, pending: false });
  cache["r::s"] = { key: "s", pending: true, exchanges: [{ seq: 0, role: "tool", content: "live" }] };
  expect(await open()).toBeNull();
  expect(cache["r::s"].exchanges.at(-1).content).toBe("live");
  expect(cache["r::s"].pending).toBe(true);
  expect(failures["r::s"].status).toBe(0);
});

it.each(["failed", "delayed", "sameText", "reselected", "confirmed"])("manual sync %s", async mode => {
  const old = { seq: 601, role: "user", content: "继续", mindfs_id: "id1" };
  local.base.mockResolvedValue({ key: "s", exchanges: [old] });
  const cache: Record<string, any> = {};
  const loaded: Record<string, boolean> = {};
  const noop = () => {};
  const { handleSyncSession } = useSessionSyncAction({
    rootSessionKey: () => "r::s", setSyncingSessionKeys: noop, currentRootIdRef: { current: "r" },
    sessionCacheRef: { current: cache }, getNodeIdForRoot: () => "node", clearSessionStale: noop,
    loadedSessionRef: { current: loaded }, setSelectedSession: noop, drawerSessionByRootRef: { current: {} },
    scopedRootKey: () => "r", bumpCacheVersion: noop,
  } as any);
  const wait = Promise.withResolvers<any>();
  io.sync.mockReturnValueOnce(wait.promise);
  beginWindowSelection("r", "s", "node");
  const sync = handleSyncSession({ key: "s" } as any);
  const fresh = { seq: mode === "delayed" ? 603 : 0, role: "user", content: "继续", mindfs_id: "id2" };
  cache["r::s"] = { key: "s", exchanges: [old, fresh, { seq: 0, role: "tool", content: "live" }] };
  if (mode === "reselected") {
    beginWindowSelection("r", "s", "other");
    beginWindowSelection("r", "s", "node");
  }
  const exchanges = mode === "confirmed" ? [{ ...fresh, seq: 603 }] : [];
  wait.resolve(mode === "failed" ? null : { key: "s", exchanges, pending: false });
  await sync;
  const rows = cache["r::s"].exchanges;
  expect(rows.filter((row: any) => row.mindfs_id === "id2")).toEqual(mode === "confirmed" ? exchanges : [fresh]);
  const applied = !["failed", "reselected"].includes(mode);
  expect(!!loaded["r::s"]).toBe(applied);
  expect(local.refresh).toHaveBeenCalledTimes(applied ? 1 : 0);
  if (applied) expect(local.refresh).toHaveBeenCalledWith(expect.objectContaining({ nodeId: "node" }));
  expect(local.error).toHaveBeenCalledTimes(mode === "failed" ? 1 : 0);
});
