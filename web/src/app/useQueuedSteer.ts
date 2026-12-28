import { useEffect, useRef, useState } from "react";
import type { QueuedUserMessage } from "../shared/sessionTypes";
import type { WSStatus } from "./appSession";
import { getRootNodeId } from "../services/net/rootNode";
import { subscribeSettledSteer } from "../services/session/sessionSteerResult";
import { sessionService } from "../services/session";
import { alertDialog, confirmDialog } from "../services/dialog";
import { translateNow } from "../i18n";

export function useQueuedSteer({ actionBarQueuedMessages, actionBarSession, currentRootId, status }: { actionBarQueuedMessages: QueuedUserMessage[]; actionBarSession: any; currentRootId: string | null; status: WSStatus }) {
  const queueRef = useRef(actionBarQueuedMessages);
  queueRef.current = actionBarQueuedMessages;
  const sessionKey = actionBarSession?.key || actionBarSession?.session_key;
  const nodeId = actionBarSession?._nodeId || actionBarSession?.projectNodeId || (currentRootId ? getRootNodeId(currentRootId) : undefined);
  const scope = JSON.stringify([currentRootId, nodeId, sessionKey]);
  const scopeRef = useRef({ key: scope, pending: new Set<string>(), settled: new Set<string>(), queueAtDisconnect: null as QueuedUserMessage[] | null });
  if (scopeRef.current.key !== scope) {
    scopeRef.current = { key: scope, pending: new Set(), settled: new Set(), queueAtDisconnect: null };
  }
  const scopeState = scopeRef.current;
  const [localSteers, setLocalSteers] = useState<{ scope: typeof scopeState; values: Record<string, "sending" | "unknown"> }>({ scope: scopeState, values: {} });
  useEffect(() => {
    setLocalSteers({ scope: scopeState, values: {} });
  }, [scopeState]);
  useEffect(() => subscribeSettledSteer(event => {
    if (scopeRef.current !== scopeState || event.rootId !== currentRootId || event.sessionKey !== sessionKey || (event.nodeId && event.nodeId !== nodeId)) return;
    const row = queueRef.current.find(item => item.id === event.queueId);
    if (!row || row.steer_state) {
      scopeState.settled.delete(event.queueId);
      scopeState.pending.delete(event.queueId);
      setLocalSteers(previous => {
        if (previous.scope !== scopeState || !previous.values[event.queueId]) return previous;
        const values = { ...previous.values };
        delete values[event.queueId];
        return { scope: scopeState, values };
      });
    } else {
      scopeState.settled.add(event.queueId);
    }
  }), [currentRootId, nodeId, scopeState, sessionKey]);
  useEffect(() => {
    if (scopeRef.current !== scopeState) return;
    if (status !== "connected" && !scopeState.queueAtDisconnect) scopeState.queueAtDisconnect = actionBarQueuedMessages;
    const reconciled = status === "connected" && scopeState.queueAtDisconnect !== null && scopeState.queueAtDisconnect !== actionBarQueuedMessages;
    if (reconciled) scopeState.queueAtDisconnect = null;
    for (const id of scopeState.settled) {
      const item = actionBarQueuedMessages.find(row => row.id === id);
      if (!item || item.steer_state) {
        scopeState.settled.delete(id);
        scopeState.pending.delete(id);
      }
    }
    setLocalSteers(previous => {
      if (previous.scope !== scopeState) return previous;
      const next = { ...previous.values };
      let changed = false;
      for (const id of Object.keys(next)) {
        const item = actionBarQueuedMessages.find(row => row.id === id);
        if (!item || item.steer_state || scopeState.settled.has(id) || (reconciled && next[id] === "unknown")) { delete next[id]; scopeState.pending.delete(id); scopeState.settled.delete(id); changed = true; }
        else if (status !== "connected" && next[id] === "sending") { next[id] = "unknown"; changed = true; }
      }
      return changed ? { scope: scopeState, values: next } : previous;
    });
  }, [actionBarQueuedMessages, scopeState, status]);
  const handleSteerQueuedMessage = async (id: string, token: string) => {
    const root = currentRootId;
    const key = sessionKey;
    const requestScope = scopeState;
    if (!root || !key || scopeState.pending.has(id)) return;
    const item = actionBarQueuedMessages.find(row => row.id === id);
    const steerMode = item?.steer_mode;
    if (!item || item.steer_token !== token) return;
    scopeState.pending.add(id);
    if (steerMode === "tool_batch" && !await confirmDialog({ message: translateNow("action.queueSteerClaudeConfirm") })) {
      scopeState.pending.delete(id);
      return;
    }
    if (scopeRef.current !== requestScope) { requestScope.pending.delete(id); return; }
    const ticket = queueRef.current.find(row => row.id === id);
    if (ticket?.steer_token !== token || ticket.steer_mode !== steerMode || ticket.steer_state) {
      requestScope.pending.delete(id);
      return;
    }
    setLocalSteers(previous => previous.scope === requestScope ? { scope: requestScope, values: { ...previous.values, [id]: "sending" } } : previous);
    const failed = () => {
      requestScope.pending.delete(id);
      if (scopeRef.current !== requestScope) return;
      setLocalSteers(previous => {
        if (previous.scope !== requestScope) return previous;
        const values = { ...previous.values };
        delete values[id];
        return { scope: requestScope, values };
      });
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
  const visibleSteers = localSteers.scope === scopeState ? localSteers.values : {};
  return {
    actionBarQueuedMessages: actionBarQueuedMessages.map(item => visibleSteers[item.id] && !item.steer_state ? { ...item, steer_state: visibleSteers[item.id] } : item),
    handleSteerQueuedMessage,
  };
}
