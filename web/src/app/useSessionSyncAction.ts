import { windowSelection } from "../services/session/sessionWindowFetch";
import { mergeSessionExchanges } from "../services/session/sessionExchangeMerge";
import { sessionActivity } from "../shared/streamActivity";
import { currentUser } from "../services/net/authGate";
import { scopeSessionKey } from "../shared/scope";
import { sessionHistoryBlocks } from "./sessionHistoryBlocks";
import { useCallback } from "react";
import { toSessionItem, type SessionItem } from "./appSession";
import { useI18n } from "../i18n";
import { reportError } from "../services/net/error";
import { isTransientExchange, syncSession, type Session } from "../services/session";
import { mergeSessionItems } from "../services/session/sessionListMerge";
import { notifySessionWindowRefresh } from "../services/session/sessionWindowRefresh";
import type { UseSessionLifecycleParams } from "./useSessionLifecycleTypes";

// 手动同步必须把仍在内存中的瞬时尾部合回全量同步快照。
type Params = Pick<UseSessionLifecycleParams,
  | "rootSessionKey"
  | "setSyncingSessionKeys"
  | "currentRootIdRef"
  | "sessionCacheRef"
  | "getNodeIdForRoot"
  | "clearSessionStale"
  | "loadedSessionRef"
  | "sessionWrites"
  | "setSelectedSession"
  | "drawerSessionByRootRef"
  | "scopedRootKey"
  | "setDrawerSessionForRoot"
  | "bumpCacheVersion"
>;

const syncing = new Map<string, object>();
function account() {
  const user = currentUser();
  return JSON.stringify([user?.id, user?.username]);
}

export function useSessionSyncAction(params: Params) {
  const { t } = useI18n();
  const {
    rootSessionKey,
    setSyncingSessionKeys,
    currentRootIdRef,
    sessionCacheRef,
    getNodeIdForRoot,
    clearSessionStale,
    loadedSessionRef,
    sessionWrites,
    setSelectedSession,
    drawerSessionByRootRef,
    scopedRootKey,
    setDrawerSessionForRoot,
    bumpCacheVersion,
  } = params;
  const handleSyncSession = useCallback(
    async (session: SessionItem) => {
      const sessionKey = session?.key || session?.session_key;
      const rootID =
        (session?.root_id as string | undefined) || currentRootIdRef.current;
      if (!rootID || !sessionKey || sessionKey.startsWith("pending-")) return;

      const nodeId = session._nodeId || getNodeIdForRoot(rootID);
      const cacheKey = nodeId && nodeId !== getNodeIdForRoot(rootID)
        ? scopeSessionKey(nodeId, rootID, sessionKey) : rootSessionKey(rootID, sessionKey);
      const owner = {};
      const user = account();
      const selection = windowSelection(rootID, sessionKey, nodeId);
      const revision = selection?.revision;
      const initialActivity = sessionActivity(cacheKey);
      const isCurrent = () => syncing.get(cacheKey) === owner && account() === user
        && selection === windowSelection(rootID, sessionKey, nodeId) && revision === selection?.revision;
      syncing.set(cacheKey, owner);
      setSyncingSessionKeys((prev) => {
        const next = new Set(prev);
        next.add(cacheKey);
        next.add(sessionKey);
        return next;
      });
      try {
        const result = await syncSession(rootID, sessionKey, { full: true, nodeId, isCurrent });
        if (!isCurrent()) return;
        const synced = result.session;
        if (!synced || result.failure) {
          reportError("session.sync_failed", t("session.syncFailed"));
          return;
        }
        // IDB can lag live user rows. Keep positive seqs absent from the response,
        // and reconcile optimistic and tool echoes using their own identities.
        const localTransientTail = (() => {
          const cachedExchanges = Array.isArray(
            (sessionCacheRef.current[cacheKey] as any)?.exchanges,
          )
            ? ((sessionCacheRef.current[cacheKey] as any).exchanges as any[])
            : [];
          const present = new Set<string>();
          const presentText = new Set<string>();
          const identities = new Set<string>();
          const identity = (row: any) => [row.request_id && "request:" + row.request_id,
            row.mindfs_id && "turn:" + row.mindfs_id].filter(Boolean);
          const syncedExchanges = Array.isArray((synced as any)?.exchanges)
            ? ((synced as any).exchanges as any[])
            : [];
          for (const ex of syncedExchanges) {
            const callId = `${(ex as any)?.toolCall?.callId || ""}`.trim();
            if (callId) present.add(callId);
            if (ex.role === "user") identity(ex).forEach(id => identities.add(id));
            presentText.add(
              `${String((ex as any)?.role || "").toLowerCase()}|${String(
                (ex as any)?.content || "",
              )}`,
            );
          }
          const syncedAux = ((synced as any)?.exchange_aux || {}) as Record<
            string,
            any[]
          >;
          for (const items of Object.values(syncedAux)) {
            for (const aux of items || []) {
              const callId = `${(aux as any)?.toolcall?.callId || ""}`.trim();
              if (callId) present.add(callId);
            }
          }
          for (const ex of cachedExchanges) {
            if (!isTransientExchange(ex) && ex.role === "user") identity(ex).forEach(id => identities.add(id));
          }
          return cachedExchanges.filter((ex) => {
            if (!isTransientExchange(ex)) return false;
            const role = String((ex as any)?.role || "").toLowerCase();
            if (role === "tool") {
              const callId = `${(ex as any)?.toolCall?.callId || ""}`.trim();
              return !callId || !present.has(callId);
            }
            const content = String((ex as any)?.content || "");
            if (role === "user") return !identity(ex).some(id => identities.has(id));
            if (!content) return false;
            return !presentText.has(`${role}|${content}`);
          });
        })();
        const cached = sessionCacheRef.current[cacheKey];
        const syncedExchanges = [
          ...mergeSessionExchanges(cached?.exchanges, synced.exchanges),
          ...(synced.exchanges || []).filter(isTransientExchange),
        ];
        const activity = sessionActivity(cacheKey);
        const normalized = {
          ...synced,
          root_id: rootID,
          _nodeId: nodeId,
          pending: activity && activity !== initialActivity ? activity.pending : synced.pending,
          exchange_aux: { ...cached?.exchange_aux, ...synced.exchange_aux },
          key: sessionKey,
          blocks: sessionHistoryBlocks(cacheKey, synced, sessionCacheRef.current[cacheKey]),
          exchanges: [...syncedExchanges, ...localTransientTail],
        } as Session;
        sessionCacheRef.current[cacheKey] = normalized;
        loadedSessionRef.current[cacheKey] = true;
        clearSessionStale(rootID, sessionKey);

        const nextItem = toSessionItem(rootID, normalized);
        if (nextItem) {
          sessionWrites.mergeIncoming([nextItem]);
        }

        setSelectedSession((prev) => {
          const prevKey = prev?.key || prev?.session_key;
          const prevRoot =
            (prev?.root_id as string | undefined) || currentRootIdRef.current;
          if (!prev || prevKey !== sessionKey || prevRoot !== rootID || (prev._nodeId && prev._nodeId !== nodeId)) {
            return prev;
          }
          return toSessionItem(rootID, {
            ...(prev as any),
            ...(normalized as any),
            key: sessionKey,
            session_key: sessionKey,
            root_id: rootID,
          });
        });

        if (nodeId === getNodeIdForRoot(rootID) && drawerSessionByRootRef.current[scopedRootKey(rootID)]?.key === sessionKey) {
          setDrawerSessionForRoot(rootID, normalized);
        }

        bumpCacheVersion();
        notifySessionWindowRefresh({ rootId: rootID, sessionKey, nodeId, reason: "manual_sync" });
      } catch {
        if (isCurrent()) reportError("session.sync_failed", t("session.syncFailed"));
      } finally {
        if (syncing.get(cacheKey) !== owner) return;
        syncing.delete(cacheKey);
        setSyncingSessionKeys((prev) => {
          const next = new Set(prev);
          next.delete(cacheKey);
          next.delete(sessionKey);
          return next;
        });
      }
    },
    [
      bumpCacheVersion,
      clearSessionStale,
      mergeSessionItems,
      rootSessionKey,
      setDrawerSessionForRoot,
    ],
  );

  return { handleSyncSession };
}
