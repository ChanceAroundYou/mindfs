import { beforeEach, expect, it, vi } from "vitest";

const io = vi.hoisted(() => ({ read: vi.fn(), ready: vi.fn(), sync: vi.fn() }));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => ({id:"u"}) }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "node" }));
vi.mock("../src/services/net/base", () => ({ appURL: (path:string) => path }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: io.read }));
vi.mock("../src/services/session", async () => ({
  getSessionWindow: (await import("../src/services/session/sessionWindowFetch")).fetchSessionWindow,
  composeLoadedExchanges: (await import("../src/services/session/sessionExchangeMerge")).composeLoadedExchanges,
  sessionService: { markSessionReady: io.ready }, syncSession:io.sync,
  OPEN_SESSION_WINDOW_REUSE_MS:2000, SESSION_WINDOW_SIZE:8,
  setWindowedView:vi.fn(), clearWindowedView:vi.fn(),
}));
vi.mock("react", () => ({ useCallback: (fn:any) => fn }));
vi.mock("../src/app/appMisc", () => ({ useResponsive: () => ({isMobile:true}) }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({}) }));
vi.mock("../src/app/useSessionSelection", () => ({ useSessionSelection: () => ({}) }));
vi.mock("../src/app/useSessionListLoading", () => ({ useSessionListLoading: () => ({}) }));
vi.mock("../src/app/useSessionSyncAction", () => ({ useSessionSyncAction: () => ({}) }));

import { useSessionLifecycle } from "../src/app/useSessionLifecycle";
import { beginWindowSelection, fetchSessionWindow } from "../src/services/session/sessionWindowFetch";

const response=(text:string)=>({session:{key:"s",pending:true,exchanges:[{seq:601,role:"user",content:text}]},window_meta:{maxSeq:601}});
beforeEach(()=>{vi.clearAllMocks();io.ready.mockResolvedValue(true);});
function fixture(){
  beginWindowSelection("r","s","node");
  const cache:Record<string,any>={};
  const {restoreActiveSession}=useSessionLifecycle({
    sessionCacheRef:{current:cache}, rootSessionKey:()=>"r::s",anchorSeqRef:{current:0},
    sessionCacheAccessRef:{current:{}},loadingSessionRef:{current:{}},sessionLoadFailureRef:{current:{}},
    resolvePendingForSession:()=>true,enforceSessionCacheBound:vi.fn(),bumpCacheVersion:vi.fn(),
  } as any);
  return {cache,open:()=>restoreActiveSession("r","s","node")};
}

it.each([true,false])("a viewer refresh cannot drop first-open replay, refresh first = %s",async freshFirst=>{
  const {cache,open}=fixture();
  const old=Promise.withResolvers<any>(),fresh=Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(old.promise).mockReturnValueOnce(fresh.promise);
  const restored=open();
  const viewer=fetchSessionWindow("r","s",{latest:8,nodeId:"node",reuseWithinMs:0});
  if(freshFirst){fresh.resolve(response("fresh"));await viewer;}
  old.resolve(response("old"));
  await new Promise(resolve=>setTimeout(resolve,0));
  if(!freshFirst)fresh.resolve(response("fresh"));
  await Promise.all([restored,viewer]);
  expect(io.ready).toHaveBeenCalledTimes(1);
  expect(cache["r::s"].exchanges[0].content).toBe("fresh");
  expect(io.read).toHaveBeenCalledTimes(2);
  expect(io.sync).not.toHaveBeenCalled();
});
it("preserves tools arriving while the persisted window is loading",async()=>{
  const {cache,open}=fixture();
  const old=Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(old.promise);
  const restored=open();
  const progress={seq:0,role:"tool",content:"tool in flight"};
  cache["r::s"]={key:"s",exchanges:[progress]};
  old.resolve(response("继续"));
  await restored;
  expect(cache["r::s"].exchanges.at(-1)).toBe(progress);
});
it("does not mount a stale session after switching away and back",async()=>{
  const {open}=fixture();
  const old=Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(old.promise);
  const restored=open();
  beginWindowSelection("r","other","node");
  beginWindowSelection("r","s","node");
  old.resolve(response("old"));
  await restored;
  expect(io.ready).not.toHaveBeenCalled();
});

it("replays the active project once before the startup root list arrives",async()=>{
  const {replayRootsOnConnect}=await import("../src/app/startupRoots");
  const managed=new Set<string>();
  expect([...replayRootsOnConnect(managed,"r","node","node")]).toEqual(["r"]);
  expect(managed.size).toBe(0);
  expect([...replayRootsOnConnect(managed,"r","other","node")]).toEqual([]);
  managed.add("r");
  expect([...replayRootsOnConnect(managed,"r","node","node")]).toEqual(["r"]);
});

it("keeps the stream subscription when a refresh supersedes fallback sync",async()=>{
  const {open}=fixture();
  const fallback=Promise.withResolvers<any>();
  const entered=Promise.withResolvers<void>();
  io.read.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(response("fresh"));
  io.sync.mockImplementationOnce(()=>{entered.resolve();return fallback.promise;});
  const log=vi.spyOn(console,"error").mockImplementation(()=>{});
  const restored=open();
  await entered.promise;
  await fetchSessionWindow("r","s",{latest:8,nodeId:"node",reuseWithinMs:0});
  fallback.resolve(response("old"));
  expect(await restored).toBeNull();
  expect(io.ready).toHaveBeenCalledTimes(1);
  log.mockRestore();
});
