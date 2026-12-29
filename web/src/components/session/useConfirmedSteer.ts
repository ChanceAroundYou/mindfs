import { getSteerPreviews, overlaySteers, subscribeSteerPreviews } from "../../services/session/sessionSteerOverlay";
import { sessionService } from "../../services/session";
import { useMemo, useSyncExternalStore, useCallback, useEffect, useRef, type Dispatch, type SetStateAction } from "react";
import { getAppSteerConfirmations, mergeConfirmedSteer, mergeSteerHistory, subscribeConfirmedSteer } from "../../services/session/sessionSteerResult";
import { scopeSessionKey } from "../../shared/scope";
import type { SessionBlock } from "../../shared/sessionTypes";
import type { ExchangeArray } from "./sessionViewerTypes";

export function useConfirmedSteer(rootId: string | null | undefined, sessionKey: string | null, sessionNodeId: string | undefined, activeId: string | null, visibleExchanges: ExchangeArray, setVisibleBlocks: Dispatch<SetStateAction<Record<string, SessionBlock[]>>>) {
  const nodeId = sessionNodeId || activeId;
  const cacheKey = rootId && sessionKey ? scopeSessionKey(nodeId, rootId, sessionKey) : "";
  const rows = useRef(visibleExchanges);
  rows.current = visibleExchanges;
  useEffect(() => subscribeConfirmedSteer(event => {
    if (event.rootId !== rootId || event.sessionKey !== sessionKey || (event.nodeId && event.nodeId !== nodeId)) return;
    setVisibleBlocks(previous => mergeConfirmedSteer(previous, rows.current, event));
  }), [rootId, sessionKey, nodeId, setVisibleBlocks]);
  // Read the same bounded journal as the App when applying a page. This also
  // covers confirmations that arrived before this viewer mounted.
  return useCallback((incoming: Record<string, SessionBlock[]>, incomingRows: ExchangeArray, previous: Record<string, SessionBlock[]>) =>
    mergeSteerHistory(incoming, incomingRows, previous, rows.current, getAppSteerConfirmations(cacheKey)), [cacheKey]);
}

export function useSteerOverlay(rootId: string | null | undefined, sessionKey: string | null, nodeId: string | null | undefined, rows: ExchangeArray, blocks: Record<string, SessionBlock[]>) {
  const key = sessionKey && rootId ? scopeSessionKey(nodeId, rootId, sessionKey) : "";
  const previews = useSyncExternalStore(subscribeSteerPreviews, () => key ? getSteerPreviews(key) : undefined, () => undefined);
  return useMemo(() => overlaySteers(blocks, rows, previews), [blocks, rows, previews]);
}

export async function dismissSteerNotice(root: string, key: string, id: string) {
  return sessionService.removeQueuedMessage(root, key, id);
}
