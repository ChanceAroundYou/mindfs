import type { SteerStatus } from "../shared/sessionTypes";
import { appSteerConfirmations, appSteerScope, mergeConfirmedSteer, notifyConfirmedSteer, notifySettledSteer } from "../services/session/sessionSteerResult";
import { scopeSessionKey } from "../shared/scope";
import type { RealtimeEventsContext } from "./useRealtimeEventsContext";

export function createSteerResultHandler(ctx: RealtimeEventsContext, reloadSessionForReplay: (root: string, session: string) => Promise<void>) {
  const { sessionCacheRef } = ctx.refs;
  const { bumpCacheVersion } = ctx.actions;
  const { rootSessionKey } = ctx.values;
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
    if (["sent", "agy_sent", "confirmed", "unknown", "record_failed", "rejected", "stale"].includes(payload.status)) {
      notifySettledSteer({ rootId: rootID, sessionKey, nodeId, queueId: queueID });
    }
    if (payload.status === "confirmed" || payload.status === "sent" || payload.status === "agy_sent") {
      if (typeof payload.content === "string" && Number.isSafeInteger(payload.user_seq) && payload.user_seq > 0 && typeof payload.mindfs_id === "string" && payload.mindfs_id) {
        const result = { rootId: rootID, sessionKey, nodeId, queueId: queueID, userSeq: payload.user_seq, mindfsId: payload.mindfs_id, content: payload.content, anchorTool: typeof payload.steer_anchor_tool === "string" ? payload.steer_anchor_tool : "", anchorKind: payload.steer_anchor_kind === "thought" ? "thought" as const : payload.steer_anchor_kind === "assistant_text" ? "assistant_text" as const : undefined, anchorOffset: Number.isSafeInteger(payload.steer_anchor_offset) ? payload.steer_anchor_offset : 0, timestamp: typeof payload.steer_timestamp === "string" ? payload.steer_timestamp : undefined, status: payload.status as SteerStatus };
        appSteerConfirmations.add(appSteerScope(cacheKey), result);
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
  };
}
