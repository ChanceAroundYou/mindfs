import { useEffect, useRef, useState } from "react";
import type { QueuedUserMessage } from "../shared/sessionTypes";
import type { WSStatus } from "./appSession";
import { getRootNodeId } from "../services/net/rootNode";
import { subscribeSettledSteer } from "../services/session/sessionSteerResult";
import { sessionService } from "../services/session";
import { alertDialog, confirmDialog } from "../services/dialog";
import { translateNow } from "../i18n";

export function useQueuedSteer({ actionBarQueuedMessages, actionBarSession, currentRootId, status }: { actionBarQueuedMessages: QueuedUserMessage[]; actionBarSession: any; currentRootId: string | null; status: WSStatus }) {
  const steerPending = useRef(new Set<string>());
  const steerSettled = useRef(new Set<string>());
  const queueAtDisconnect = useRef<QueuedUserMessage[] | null>(null);
  const queueRef = useRef(actionBarQueuedMessages);
  queueRef.current = actionBarQueuedMessages;
  useEffect(() => subscribeSettledSteer(event => {
    const key = actionBarSession?.key || actionBarSession?.session_key;
    const node = actionBarSession?._nodeId || actionBarSession?.projectNodeId || (currentRootId ? getRootNodeId(currentRootId) : undefined);
    if (event.rootId === currentRootId && event.sessionKey === key && (!event.nodeId || event.nodeId === node)) steerSettled.current.add(event.queueId);
  }), [currentRootId, actionBarSession]);
  const [localSteers, setLocalSteers] = useState<Record<string, "sending" | "unknown">>({});
  useEffect(() => {
    if (status !== "connected" && !queueAtDisconnect.current) queueAtDisconnect.current = actionBarQueuedMessages;
    const reconciled = status === "connected" && queueAtDisconnect.current !== null && queueAtDisconnect.current !== actionBarQueuedMessages;
    if (reconciled) queueAtDisconnect.current = null;
    setLocalSteers(previous => {
      const next = { ...previous };
      let changed = false;
      for (const id of Object.keys(next)) {
        const item = actionBarQueuedMessages.find(row => row.id === id);
        if (!item || item.steer_state || steerSettled.current.has(id) || (reconciled && next[id] === "unknown")) { delete next[id]; steerPending.current.delete(id); steerSettled.current.delete(id); changed = true; }
        else if (status !== "connected" && next[id] === "sending") { next[id] = "unknown"; changed = true; }
      }
      return changed ? next : previous;
    });
  }, [actionBarQueuedMessages, status]);
  const handleSteerQueuedMessage = async (id: string, token: string) => {
    const root = currentRootId;
    const key = actionBarSession?.key || actionBarSession?.session_key;
    if (!root || !key || steerPending.current.has(id)) return;
    const item = actionBarQueuedMessages.find(row => row.id === id);
    const steerMode = item?.steer_mode;
    if (!item || item.steer_token !== token) return;
    steerPending.current.add(id);
    if (steerMode === "tool_batch" && !await confirmDialog({ message: translateNow("action.queueSteerClaudeConfirm") })) {
      steerPending.current.delete(id);
      return;
    }
    const ticket = queueRef.current.find(row => row.id === id);
    if (ticket?.steer_token !== token || ticket.steer_mode !== steerMode || ticket.steer_state) {
      steerPending.current.delete(id);
      return;
    }
    setLocalSteers(previous => ({ ...previous, [id]: "sending" }));
    const failed = () => {
      steerPending.current.delete(id);
      setLocalSteers(previous => { const next = { ...previous }; delete next[id]; return next; });
      void alertDialog(translateNow("action.queueSteerFailed"));
    };
    try {
      if (!await sessionService.steerQueuedMessage(root, key, id, token, steerMode)) {
        failed();
      }
    } catch {
      failed();
    }
  };
  return {
    actionBarQueuedMessages: actionBarQueuedMessages.map(item => localSteers[item.id] && !item.steer_state ? { ...item, steer_state: localSteers[item.id] } : item),
    handleSteerQueuedMessage,
  };
}
