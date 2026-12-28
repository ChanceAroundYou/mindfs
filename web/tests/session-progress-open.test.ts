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
    clearLocalPendingForSession:vi.fn(),resolvePendingForSession:()=>true,enforceSessionCacheBound:vi.fn(),bumpCacheVersion:vi.fn(),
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
  expect((await restored)?.exchanges?.[0].content).toBe("fresh");
  expect(io.ready).toHaveBeenCalledTimes(1);
  log.mockRestore();
});

it.each(["window", "sync"])("preserves confirmed additions across delayed %s", async source => {
  const {cache,open}=fixture();
  const delayed=Promise.withResolvers<any>();
  if (source === "window") io.read.mockReturnValueOnce(delayed.promise);
  else {
    io.read.mockRejectedValueOnce(new Error("offline"));
    io.sync.mockReturnValueOnce(delayed.promise);
  }
  const first=open();
  const row={seq:601,role:"user",mindfs_id:"turn"};
  const original={seq:601,pos:0,type:"text",text:"original"};
  const {mergeConfirmedSteer}=await import("../src/services/session/sessionSteerResult");
  const blocks=mergeConfirmedSteer({"601":[original]},[row],{
    rootId:"r",sessionKey:"s",queueId:"q",userSeq:601,mindfsId:"turn",content:"addition",
  });
  cache["r::s"]={key:"s",exchanges:[row],blocks};
  const res=response("old");
  Object.assign(res.session,{exchanges:[row],blocks:{"601":[{...original,text:"edited"}]}});
  delayed.resolve(res);
  await first;
  expect(cache["r::s"].blocks["601"].map((x:any)=>x.text)).toEqual(["edited","\n\naddition"]);
});
it("supersedes a stalled fallback without waiting for it and deduplicates reentry", async () => {
  const {cache, open} = fixture();
  const fallback = Promise.withResolvers<any>();
  const entered = Promise.withResolvers<void>();
  io.read.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(response("fresh"));
  io.sync.mockImplementationOnce(() => { entered.resolve(); return fallback.promise; });
  const log = vi.spyOn(console, "error").mockImplementation(() => {});
  const first = open();
  await entered.promise;
  const refresh = fetchSessionWindow("r", "s", {latest:8, nodeId:"node", reuseWithinMs:0});
  const second = open();
  const [a, b] = await Promise.all([first, second, refresh]);
  expect(a?.exchanges[0].content).toBe("fresh");
  expect(b).toBe(a);
  expect(cache["r::s"]._windowMeta.maxSeq).toBe(601);
  expect(io.ready).toHaveBeenCalledTimes(1);
  expect(io.sync).toHaveBeenCalledTimes(1);
  fallback.resolve(response("stale"));
  log.mockRestore();
});

it.each([false, true])("uses the last live/done event during a request: %s", async (lastLive) => {
  const {cache, open} = fixture();
  const old = Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(old.promise);
  const first = open();
  const {noteStreamActivity, noteSessionCompletion} = await import("../src/shared/streamActivity");
  noteStreamActivity("r::s");
  noteSessionCompletion("r::s");
  if (lastLive) noteStreamActivity("r::s");
  const stale = response("stale");
  stale.session.pending = !lastLive;
  old.resolve(stale);
  const result = await first;
  expect(result?.pending).toBe(lastLive);
  expect(cache["r::s"].pending).toBe(lastLive);
});

it("returns the latest activity and cache when ready is waiting", async () => {
  const {cache, open} = fixture();
  const ready = Promise.withResolvers<boolean>();
  io.read.mockResolvedValueOnce(response("fresh"));
  io.ready.mockReturnValueOnce(ready.promise);
  const first = open();
  await vi.waitFor(() => expect(io.ready).toHaveBeenCalled());
  const {noteStreamActivity} = await import("../src/shared/streamActivity");
  noteStreamActivity("r::s");
  const live = {seq:0, role:"tool", content:"new"};
  cache["r::s"] = {...cache["r::s"], pending:true, exchanges:[...cache["r::s"].exchanges, live]};
  ready.resolve(true);
  const result = await first;
  expect(result?.pending).toBe(true);
  expect(result?.exchanges.at(-1)).toEqual(live);
});

it("uses the shared window's request-time activity baseline", async () => {
  const {open} = fixture();
  const delayed = Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(delayed.promise);
  const viewer = fetchSessionWindow("r", "s", {latest:8, nodeId:"node", openReader:"viewer", reuseWithinMs:2000});
  const {noteStreamActivity} = await import("../src/shared/streamActivity");
  noteStreamActivity("r::s");
  const restored = open();
  const stale = response("old");
  stale.session.pending = false;
  delayed.resolve(stale);
  await viewer;
  expect((await restored)?.pending).toBe(true);
  expect(io.read).toHaveBeenCalledTimes(1);
});

it("adopts only the last refresh with two earlier reads still stalled", async () => {
  const {cache,open}=fixture();
  const old=Promise.withResolvers<any>(), middle=Promise.withResolvers<any>();
  io.read.mockReturnValueOnce(old.promise).mockReturnValueOnce(middle.promise).mockResolvedValueOnce(response("latest"));
  const first=open();
  const refresh=()=>fetchSessionWindow("r","s",{latest:8,nodeId:"node",reuseWithinMs:0});
  const second=refresh();
  await refresh();
  await first;
  expect(cache["r::s"].exchanges[0].content).toBe("latest");
  expect(io.ready).toHaveBeenCalledTimes(1);
  old.resolve(response("old"));
  middle.resolve(response("middle"));
  await second;
  expect(cache["r::s"].exchanges[0].content).toBe("latest");
  expect(io.sync).not.toHaveBeenCalled();
});

it("keeps the latest snapshot without resubscribing during ready", async () => {
  const {cache,open}=fixture();
  const ready=Promise.withResolvers<boolean>();
  io.ready.mockReturnValueOnce(ready.promise);
  io.read.mockResolvedValueOnce(response("first")).mockResolvedValueOnce(response("second"));
  const first=open();
  await vi.waitFor(()=>expect(io.ready).toHaveBeenCalled());
  await fetchSessionWindow("r","s",{latest:8,nodeId:"node",reuseWithinMs:0});
  ready.resolve(true);
  await first;
  expect(cache["r::s"].exchanges[0].content).toBe("second");
  expect(io.ready).toHaveBeenCalledTimes(1);
});

it.each(["window","sync"])("a stale idle %s cannot erase a newer user and live tool", async source=>{
  const {cache,open}=fixture();
  const delayed=Promise.withResolvers<any>(), entered=Promise.withResolvers<void>();
  if(source==="window") io.read.mockReturnValueOnce(delayed.promise);
  else {
    io.read.mockResolvedValueOnce(null);
    io.sync.mockImplementationOnce(()=>{ entered.resolve(); return delayed.promise; });
  }
  const first=open();
  if(source==="sync") await entered.promise;
  const tool={seq:0,role:"tool",content:"running"};
  cache["r::s"]={key:"s",pending:true,exchanges:[{seq:603,role:"user"},tool]};
  const stale=response("old");
  stale.session.pending=false;
  delayed.resolve(stale);
  await first;
  expect(cache["r::s"].pending).toBe(true);
  expect(cache["r::s"].exchanges.at(-1)).toBe(tool);
});
