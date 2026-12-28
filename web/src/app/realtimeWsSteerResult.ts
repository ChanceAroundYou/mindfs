import { mergeConfirmedSteer, notifyConfirmedSteer, notifySettledSteer } from "../services/session/sessionSteerResult";
import { scopeSessionKey } from "../shared/scope";
import type { RealtimeEventsContext } from "./useRealtimeEventsContext";

export function createSteerResultHandler(ctx: RealtimeEventsContext, reloadSessionForReplay: (root: string, session: string) => Promise<void>) {
  const { sessionCacheRef } = ctx.refs;
  const { bumpCacheVersion } = ctx.actions;
  const { rootSessionKey } = ctx.values;
  const confirmedSteers = new Set<string>();
  const realtimeEventNode = (payload: any): string | undefined => {
    const node = payload?._nodeId || payload?.nodeId;
    return typeof node === "string" ? node.trim() || undefined : undefined;
  };
  return (_event: any, payload: any) => {
    const rootID = typeof payload?.root_id === "string" ? payload.root_id : "";
    const sessionKey = typeof payload?.session_key === "string" ? payload.session_key : "";
    const queueID = typeof payload?.queue_id === "string" ? payload.queue_id : "";
    if (!rootID || !sessionKey || !queueID) return;
    const nodeId = realtimeEventNode(payload);
    const cacheKey = nodeId ? scopeSessionKey(nodeId, rootID, sessionKey) : rootSessionKey(rootID, sessionKey);
    if (["confirmed", "unknown", "record_failed", "rejected", "stale"].includes(payload.status)) {
      notifySettledSteer({ rootId: rootID, sessionKey, nodeId: realtimeEventNode(payload), queueId: queueID });
    }
    if (payload.status === "confirmed") {
      const resultKey = `${cacheKey}:${queueID}`;
      if (!confirmedSteers.has(resultKey)) {
        confirmedSteers.add(resultKey);
        if (typeof payload.content === "string" && Number.isSafeInteger(payload.user_seq) && payload.user_seq > 0 && typeof payload.mindfs_id === "string" && payload.mindfs_id) {
          const result = { rootId: rootID, sessionKey, nodeId: realtimeEventNode(payload), queueId: queueID, userSeq: payload.user_seq, mindfsId: payload.mindfs_id, content: payload.content };
          const cached = sessionCacheRef.current[cacheKey];
          if (cached) {
            const blocks = mergeConfirmedSteer(cached.blocks || {}, cached.exchanges || [], result);
            if (blocks !== cached.blocks) {
              sessionCacheRef.current[cacheKey] = { ...cached, blocks };
              bumpCacheVersion();
            }
          }
          notifyConfirmedSteer(result);
        } else {
          void reloadSessionForReplay(rootID, sessionKey);
        }
      }

    }
  };
}
