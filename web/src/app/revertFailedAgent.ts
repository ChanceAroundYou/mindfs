import type { PendingSend } from "./appSession";
import type { SendMessageParams } from "./useSendMessageTypes";
import { writePatchMultiProjectSession } from "./appSessionWrites";

type RollbackState = Pick<SendMessageParams, "sessionCacheRef" | "rootSessionKey" |
  "getNodeIdForRoot" | "sessionWrites" | "setMultiProjectSessionGroups" | "updateSessionAgentForKey">;

// 只允许当前这条请求回滚。异步拒收不能把后一次发送切回旧 Agent。
export function revertFailedAgent(state: RollbackState, pending: PendingSend): boolean {
  const { rootId, sessionKey, previousAgentConfig: prev, requestId } = pending;
  if (!sessionKey || !prev || !requestId) return false;
  const key = state.rootSessionKey(rootId, sessionKey);
  const cached = state.sessionCacheRef.current[key];
  const exchanges = cached?.exchanges || [];
  const latest = exchanges[exchanges.length - 1];
  if (!cached || latest?.role !== "user" || !("request_id" in latest) || latest.request_id !== requestId) return false;
  const node = state.getNodeIdForRoot(rootId) || "";
  state.sessionCacheRef.current[key] = {
    ...cached, ...prev,
    exchanges: [...exchanges.slice(0, -1), { ...latest, pending_ack: false }],
  };
  state.updateSessionAgentForKey(rootId, sessionKey, prev.agent || "", prev.model,
    prev.mode, prev.effort, prev.fast_service, undefined, prev.shell);
  state.sessionWrites.patchItems(
    item => (item.key || item.session_key) === sessionKey &&
      (!item.root_id || item.root_id === rootId) && (!node || !item._nodeId || item._nodeId === node),
    item => ({ ...item, ...prev }),
  );
  state.setMultiProjectSessionGroups(groups =>
    writePatchMultiProjectSession(groups, rootId, sessionKey, node, item => ({ ...item, ...prev })),
  );
  return true;
}
