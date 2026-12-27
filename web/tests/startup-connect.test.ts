import { expect,it,vi } from "vitest";
import { createRealtimeWsHandlers } from "../src/app/realtimeWsHandlers";
import { sessionService } from "../src/services/session";

it("only invalidates a subscribed node if its list has started",()=>{
  const roots=vi.fn(), reload=vi.fn();
  const ids=new Set<string>();
  const node=vi.spyOn(sessionService,"nodeId","get").mockReturnValue("a");
  const ctx:any={ refs:{currentRootIdRef:{current:null},managedRootIdsRef:{current:ids},pendingRequestRef:{current:{}},boundSessionByRootRef:{current:{}}},
    setters:{setStatus:vi.fn()},actions:{refreshManagedRoots:roots,scheduleMultiProjectSessionReload:reload,refreshMultiProjectReplyingSessions:vi.fn()},
    values:{multiProjectSessionsEnabled:true} };
  const connect=createRealtimeWsHandlers(ctx,{replayTargetsForAllRoots:vi.fn()} as any)["ws.connected"];
  connect({},{});
  expect(roots).toHaveBeenCalledWith({connectedNode:"a"});
  expect(reload).not.toHaveBeenCalled();
  ids.add("r");
  connect({},{});
  expect(reload).toHaveBeenCalledWith("a");
  node.mockReturnValue(null);
  connect({},{});
  expect(reload).toHaveBeenLastCalledWith();
  node.mockRestore();
});
