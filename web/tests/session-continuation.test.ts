import { it, expect, vi } from "vitest";
import { createRealtimeWsSessionStreamHandler } from "../src/app/realtimeWsSessionStream";
import { createRealtimeWsHandlers } from "../src/app/realtimeWsHandlers";
import { matchesContinuation } from "../src/components/session/useSessionTailRefresh";

const payload = {root_id:"r",_nodeId:"pc-wsl",session_key:"k",turn_id:"turn",seq:850,updated_at:"2026-12-27T13:34:15.000Z"};
it("matches the viewed subscription, including same-seq tool revisions",()=>{
  expect(matchesContinuation(payload,"r","pc-wsl","k")).toBe(true);
  expect(matchesContinuation(payload,"r","pc","k")).toBe(false);
  expect(matchesContinuation(payload,"other","pc-wsl","k")).toBe(false);
  expect(matchesContinuation(payload,"r","pc-wsl","other")).toBe(false);
});
it("advances activity without restarting a completed turn or inserting tools after its footer",()=>{
  let rows=["pc-wsl","pc"].map(_nodeId=>({_nodeId,rootId:"r",sessions:[{key:"k",_nodeId,updated_at:"2026-12-27T13:06:39.000Z"}]}));
  const mark=vi.fn(),append=vi.fn();
  const ctx:any={
    refs:{currentRootIdRef:{current:"r"},currentRootNodeIdRef:{current:"pc-wsl"},pendingBySessionRef:{current:{}},
      sessionCacheRef:{current:{k:{exchanges:[{seq:850,role:"agent",mindfs_id:"turn"}]}}}},
    setters:{sessionWrites:{canonicalPatch:vi.fn()},setMultiProjectSessionGroups:(fn:any)=>{rows=fn(rows)}},
    actions:{appendToolCallForSession:append,markSessionPending:mark,bumpCacheVersion:vi.fn()},
    values:{rootSessionKey:()=>"k"}
  };
  const stream=createRealtimeWsSessionStreamHandler(ctx,{} as any);
  const handlers=createRealtimeWsHandlers(ctx,{handleSessionStream:stream} as any);
  stream({...payload,background:true,event:{type:"tool_call",mindfs_id:"turn",data:{callId:"x"}}});
  expect(append).not.toHaveBeenCalled();
  const update=handlers["session.tail.updated"];
  update({},payload);
  update({},{...payload,updated_at:"2026-12-27T13:12:00Z"});
  expect(rows.map(r=>r.sessions[0].updated_at)).toEqual([payload.updated_at,"2026-12-27T13:06:39.000Z"]);
  expect(mark).not.toHaveBeenCalled();
  stream({...payload,event:{type:"tool_call",mindfs_id:"next",data:{callId:"new"}}});
  expect(append).toHaveBeenCalledTimes(1);
});
