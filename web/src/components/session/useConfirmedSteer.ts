import { useEffect, type Dispatch, type SetStateAction } from "react";
import { mergeConfirmedSteer, subscribeConfirmedSteer } from "../../services/session/sessionSteerResult";
import type { SessionBlock } from "../../shared/sessionTypes";
import type { ExchangeArray } from "./sessionViewerTypes";

export function useConfirmedSteer(rootId: string | null | undefined, sessionKey: string | null, sessionNodeId: string | undefined, activeId: string | null, visibleExchanges: ExchangeArray, setVisibleBlocks: Dispatch<SetStateAction<Record<string, SessionBlock[]>>>) {
  useEffect(() => subscribeConfirmedSteer(event => {
    if (event.rootId !== rootId || event.sessionKey !== sessionKey || (event.nodeId && event.nodeId !== (sessionNodeId || activeId))) return;
    setVisibleBlocks(previous => mergeConfirmedSteer(previous, visibleExchanges, event));
  }), [rootId, sessionKey, sessionNodeId, activeId, visibleExchanges, setVisibleBlocks]);
}
