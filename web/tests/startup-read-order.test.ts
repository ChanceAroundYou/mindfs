import { beforeEach, expect, it, vi } from "vitest";
import { useRootReads } from "../src/app/useRootReads";

const io = vi.hoisted(() => ({
  read: vi.fn(), notify: vi.fn(), schedule: vi.fn(), reset: vi.fn(),
  nodes: [{id:"a"}, {id:"b"}],
}));
vi.mock("react", () => ({ useCallback: (f: unknown) => f, useRef: (current: unknown) => ({current}) }));
vi.mock("../src/services/net/bootstrap", () => ({bootstrapService:{snapshot:()=>({phase:"ready"})}}));
vi.mock("../src/services/net/nodeRegistry", () => ({getNodes:()=>io.nodes,migrateLegacySingleBase:vi.fn()}));
vi.mock("../src/services/net/api", () => ({protectedJSON:vi.fn()}));
vi.mock("../src/services/net/base", () => ({appPath:vi.fn()}));
vi.mock("../src/hooks/useNodeRetry", () => ({useNodeRetry:()=>io}));
vi.mock("../src/app/managedRootNodeHealth", async original => ({
  ...await original<typeof import("../src/app/managedRootNodeHealth")>(),
  syncNodeTableHealth:vi.fn(), loadNodeManagedRoots:io.read,
}));
const root = (node:string) => ({id:"same",_nodeId:node});
function setup() {
  const refs = {
    bootstrapState:{phase:"ready"}, managedRootsRequestRef:{current:null},
    managedRootByKeyRef:{current:{} as Record<string,ReturnType<typeof root>>},
    managedRootIdsRef:{current:new Set<string>()}, nodeLoadFailuresRef:{current:[]},
    notifiedNodeFailuresRef:{current:new Set()}, notifyNodeLoadFailedRef:{current:io.notify},
  };
  const reads=useRootReads(refs as any);
  const publish=async()=>{
    const results=await reads.loadManagedRootPayloads();
    for(const item of results as any[]) {
      refs.managedRootByKeyRef.current[item._nodeId]=item;
      refs.managedRootIdsRef.current.add(item.id);
    }
  };
  return {...reads,publish};
}
beforeEach(()=>{
  vi.clearAllMocks();
  io.nodes=[{id:"a"},{id:"b"}];
  io.read.mockImplementation(async ({id})=>[root(id)]);
});
it("starts the persisted node before slower peers", async () => {
  const reads = setup();
  await reads.loadManagedRootPayloads({ preferredNode: "b" });
  expect(io.read.mock.calls.map(([node]) => node.id)).toEqual(["b", "a"]);
});

it.each([true,false])("publishes peers before single-node reconciliation, early=%s",async early=>{
  const reads=setup();
  const slow=Promise.withResolvers<any[]>();
  io.read.mockResolvedValueOnce([root("a")]).mockReturnValueOnce(slow.promise)
    .mockResolvedValueOnce([{id:"new",_nodeId:"a"}]);
  const first=reads.publish();
  await Promise.resolve();
  const earlyRead=early ? reads.readRefresh("a") : null;
  expect(io.read).toHaveBeenCalledTimes(2);
  slow.resolve([root("b")]);
  await first;
  expect(await (earlyRead ?? reads.readRefresh("a"))).toEqual([{id:"new",_nodeId:"a"},root("b")]);
  expect(io.read.mock.calls.map(([n])=>n.id)).toEqual(["a","b","a"]);
});
it("retains failure reporting, retries, table changes and explicit reloads",async()=>{
  const reads=setup();
  io.read.mockImplementationOnce(async (node,failures)=>{ failures.push(node);return []; });
  await reads.publish();
  expect(io.notify).toHaveBeenCalledWith({id:"a"});
  expect(io.schedule).toHaveBeenCalledOnce();
  await reads.readRefresh("a");
  expect(io.reset).toHaveBeenCalledOnce();
  io.nodes.push({id:"c"});
  await reads.readRefresh("a");
  await reads.loadManagedRootPayloads({force:true});
  expect(io.read.mock.calls.map(([n])=>n.id)).toEqual(["a","b","a","a","b","c","a","b","c"]);
});
