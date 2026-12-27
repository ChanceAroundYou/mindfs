import { expect, it } from "vitest";
import { keepActivityTime } from "../src/services/session/sessionListMerge";

it("keeps the running agent when a pre-send list arrives late",()=>{
  expect(keepActivityTime({agent:"codex",pending:true,updated_at:"2026-01-02"}, {agent:"claude",updated_at:"2026-01-01"}).agent).toBe("codex");
});

import { handleSessionUserMessage } from "../src/app/realtimeWsUserMessage";
import { vi } from "vitest";

it("updates matching rows on a remote send before reloading, without changing the peer or replaying stale metadata", () => {
  const ref = (current: unknown) => ({ current });
  let row = { key: "s", root_id: "r", _nodeId: "a", agent: "claude" };
  let groups = ["a","b"].map(_nodeId => ({ rootId: "r", _nodeId, sessions: [{ ...row, _nodeId }] }));
  const cache = { s: { agent: "claude", exchanges: [] } };
  const ctx = {
    refs: { sessionCacheRef: ref(cache), sessionsRef: ref([]), currentSessionRef: ref(null),
      selectedSessionRef: ref(null), currentRootNodeIdRef: ref("a") },
    setters: {
      setMultiProjectSessionPending: vi.fn(),
      sessionWrites: { patchItems: (match:any, patch:any) => { if (match(row)) row = patch(row); } },
      setMultiProjectSessionGroups: (update:any) => { groups = update(groups); },
    },
    actions: { bumpCacheVersion: vi.fn(), loadSessionsForRoot: vi.fn(), updateSessionAgentForKey: vi.fn() },
    values: { rootSessionKey: () => "s" },
  };
  for (const revision of [4,3]) {
    handleSessionUserMessage(ctx as any, {}, {
      session_key: "s", root_id: "r", _nodeId: "a", epoch: "agent", revision,
      session: {agent:"claude"}, exchange: {role:"user",seq:revision,agent:revision===4?"codex":"claude"},
    });
    expect(row.agent).toBe("codex");
    expect(groups.map(g=>g.sessions[0].agent)).toEqual(["codex","claude"]);
    expect(cache.s.agent).toBe("codex");
  }
});
