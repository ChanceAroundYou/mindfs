import { beforeEach, expect, it, vi } from "vitest";
const mocks = vi.hoisted(() => ({ user: { id: "1", username: "alice" }, request: vi.fn(), rootNode: "a" as string | undefined, active: "a" }));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => mocks.user }));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => mocks.rootNode }));
vi.mock("../src/services/net/base", () => ({ appURL: (path: string, params: URLSearchParams, node: string) => `${node || mocks.active}:${path}?${params}` }));
vi.mock("../src/services/net/api", () => ({ protectedJSON: mocks.request }));
import { fetchSessionWindow } from "../src/services/session/sessionWindowFetch";
const response = (name: string) => ({ session: { key: name }, window_meta: { total: 1 } });
beforeEach(() => { vi.useRealTimers(); mocks.user = { id: "1", username: "alice" }; mocks.rootNode = "a"; mocks.active = "a"; mocks.request.mockReset(); });

it("coalesces in-flight calls and isolates accounts and nodes", async () => {
  const first = Promise.withResolvers<any>();
  mocks.request.mockReturnValueOnce(first.promise).mockResolvedValue(response("other"));
  const a = fetchSessionWindow("isolation", "s", { latest: 8, nodeId: "a", reuseWithinMs: 2000 });
  const b = fetchSessionWindow("isolation", "s", { latest: 8, nodeId: "a", reuseWithinMs: 2000 });
  await fetchSessionWindow("isolation", "s", { latest: 8, nodeId: "b", reuseWithinMs: 2000 });
  mocks.user = { id: "2", username: "bob" };
  await fetchSessionWindow("isolation", "s", { latest: 8, nodeId: "a", reuseWithinMs: 2000 });
  expect(mocks.request).toHaveBeenCalledTimes(3);
  first.resolve(response("alice"));
  expect((await a)?.session.key).toBe("alice");
  expect((await b)?.session.key).toBe("alice");
  expect((await fetchSessionWindow("isolation", "s", { latest: 8, nodeId: "a", reuseWithinMs: 2000 }))?.session.key).toBe("other");
});

it("honors opt-in reuse including 3 seconds, expires and retries failures", async () => {
  vi.useFakeTimers(); vi.setSystemTime(1_000_000);
  mocks.request.mockResolvedValue(response("cached"));
  const opts = { nodeId: "a", latest: 2, reuseWithinMs: 3000 };
  await fetchSessionWindow("age", "s", opts);
  vi.advanceTimersByTime(2500);
  await fetchSessionWindow("age", "s", opts);
  expect(mocks.request).toHaveBeenCalledTimes(1);
  vi.advanceTimersByTime(501);
  await fetchSessionWindow("age", "s", opts);
  expect(mocks.request).toHaveBeenCalledTimes(2);
  mocks.request.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(response("retry"));
  const error = vi.spyOn(console, "error").mockImplementation(() => {});
  expect(await fetchSessionWindow("failure", "s", opts)).toBeNull();
  expect((await fetchSessionWindow("failure", "s", opts))?.session.key).toBe("retry");
  error.mockRestore();
});

it("explicit refresh bypasses and invalidates both settled and older in-flight snapshots", async () => {
  const old = Promise.withResolvers<any>();
  mocks.request.mockReturnValueOnce(old.promise).mockResolvedValueOnce(response("fresh")).mockResolvedValueOnce(response("new"));
  const opts = { nodeId: "a", latest: 8, reuseWithinMs: 2000 };
  const stale = fetchSessionWindow("refresh", "s", opts);
  expect((await fetchSessionWindow("refresh", "s", { ...opts, reuseWithinMs: 0 }))?.session.key).toBe("fresh");
  old.resolve(response("old")); await stale;
  expect((await fetchSessionWindow("refresh", "s", opts))?.session.key).toBe("new");
  expect(mocks.request).toHaveBeenCalledTimes(3);
});

it("manual refresh evicts a completed cached snapshot", async () => {
  mocks.request.mockResolvedValueOnce(response("old")).mockResolvedValueOnce(response("fresh")).mockResolvedValueOnce(response("new"));
  const opts = { nodeId: "a", latest: 8, reuseWithinMs: 2000 };
  await fetchSessionWindow("settled-refresh", "s", opts);
  expect((await fetchSessionWindow("settled-refresh", "s", { ...opts, reuseWithinMs: 0 }))?.session.key).toBe("fresh");
  expect((await fetchSessionWindow("settled-refresh", "s", opts))?.session.key).toBe("new");
  expect(mocks.request).toHaveBeenCalledTimes(3);
});

it("bounds retained entries and leaves ordinary sequential calls uncached", async () => {
  mocks.request.mockResolvedValue(response("value"));
  const opts = { nodeId: "a", latest: 8, reuseWithinMs: 2000 };
  for (let i = 0; i < 33; i++) await fetchSessionWindow(`capacity-${i}`, "s", opts);
  await fetchSessionWindow("capacity-0", "s", opts);
  expect(mocks.request).toHaveBeenCalledTimes(34);
  await fetchSessionWindow("default", "s", { nodeId: "a" });
  await fetchSessionWindow("default", "s", { nodeId: "a" });
  expect(mocks.request).toHaveBeenCalledTimes(36);
});


it("keys fallback requests by the resolved active node URL", async () => {
  mocks.rootNode = undefined;
  mocks.request.mockResolvedValueOnce(response("node-a")).mockResolvedValueOnce(response("node-b"));
  const opts = { latest: 5, reuseWithinMs: 2000 };
  expect((await fetchSessionWindow("fallback-url", "s", opts))?.session.key).toBe("node-a");
  mocks.active = "b";
  expect((await fetchSessionWindow("fallback-url", "s", opts))?.session.key).toBe("node-b");
  expect(mocks.request).toHaveBeenCalledTimes(2);
});

it("hands off one selection in either order, without reusing a previous selection",async()=>{
  vi.useFakeTimers();
  mocks.request.mockResolvedValue(response("ok"));
  for(const first of ["restore","viewer"] as const){
    const opts={latest:8,nodeId:"a",reuseWithinMs:2000};
    const {beginWindowSelection}=await import("../src/services/session/sessionWindowFetch");
    beginWindowSelection("r","s","a");
    mocks.request.mockClear();
    await fetchSessionWindow("r","s",{...opts,openReader:first});
    vi.advanceTimersByTime(5000);
    await fetchSessionWindow("r","s",{...opts,openReader:first==="viewer"?"restore":"viewer"});
    expect(mocks.request).toHaveBeenCalledTimes(1);
    beginWindowSelection("r","s","a");
    await fetchSessionWindow("r","s",{...opts,openReader:"viewer"});
    expect(mocks.request).toHaveBeenCalledTimes(2);
  }
});

it("only suppresses replay of the exact persisted tail turn", async()=>{
  const {coveredTailReset}=await import("../src/services/session/sessionWindowFetch");
  const payload={turn_id:"t",root_id:"r",_nodeId:"a"};
  const result={session:{exchanges:[{seq:3,mindfs_id:"t"}]},meta:{maxSeq:3}} as any;
  expect(coveredTailReset(payload,"r","a",result)).toBe(true);
  expect(coveredTailReset({...payload,turn_id:"new"},"r","a",result)).toBe(false);
  expect(coveredTailReset(payload,"r","b",result)).toBe(false);
  expect(coveredTailReset(payload,"x","a",result)).toBe(false);
  expect(coveredTailReset(payload,"r","a",null)).toBe(false);
});

it("drops late responses for every participant and isolates manual refresh and paging",async()=>{
  const {beginWindowSelection}=await import("../src/services/session/sessionWindowFetch");
  const old=Promise.withResolvers<any>();
  mocks.request.mockReturnValueOnce(old.promise).mockResolvedValue(response("fresh"));
  const opts={latest:8,nodeId:"a",reuseWithinMs:2000};
  beginWindowSelection("race","s","a");
  const warm=fetchSessionWindow("race","s",{...opts,openReader:"warm"});
  const joined=fetchSessionWindow("race","s",{...opts,openReader:"viewer"});
  beginWindowSelection("race","s","b");
  beginWindowSelection("race","s","a");
  await fetchSessionWindow("race","s",{...opts,openReader:"restore"});
  old.resolve(response("stale"));
  expect(await Promise.all([warm,joined])).toEqual([null,null]);
  await fetchSessionWindow("race","s",{nodeId:"a",beforeSeq:10,limit:8});
  await fetchSessionWindow("race","s",{...opts,reuseWithinMs:0});
  await fetchSessionWindow("race","s",{...opts,openReader:"viewer"});
  expect(mocks.request).toHaveBeenCalledTimes(5);
});

it("shares exactly one fresh read per reconnect with a later-mounted viewer", async () => {
  const { beginWindowSelection } = await import("../src/services/session/sessionWindowFetch");
  const opts = { nodeId: "a", latest: 8, reuseWithinMs: 2000 };
  const reconnect = { type: "ws.reconnected" };
  beginWindowSelection("reconnect", "s", "a");
  mocks.request.mockResolvedValueOnce(response("before")).mockResolvedValueOnce(response("recovered"))
    .mockResolvedValue(response("fresh"));
  await fetchSessionWindow("reconnect", "s", { ...opts, openReader: "warm" });
  const restored = await fetchSessionWindow("reconnect", "s", { ...opts, openReader: "restore", reconnect });
  expect(restored?.session.key).toBe("recovered");
  expect(await fetchSessionWindow("reconnect", "s", { ...opts, openReader: "viewer", reconnect })).toBe(restored);
  expect(mocks.request).toHaveBeenCalledTimes(2);
  const manual = await fetchSessionWindow("reconnect", "s", { ...opts, reuseWithinMs: 0 });
  expect(await fetchSessionWindow("reconnect", "s", { ...opts, reconnect })).toBe(manual);
  expect(mocks.request).toHaveBeenCalledTimes(3);
  await fetchSessionWindow("reconnect", "s", { ...opts, reconnect: { type: "ws.reconnected" } });
  await fetchSessionWindow("reconnect", "s", { ...opts, nodeId: "b", reconnect });
  expect(mocks.request).toHaveBeenCalledTimes(5);
});
