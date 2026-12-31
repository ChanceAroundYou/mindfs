/**
 * 多项目会话组与待处理提升 —— A2+A3 簇（3 个单元，~370 行）。
 *
 * 覆盖：跨节点会话组加载与分页、待处理会话提升为正式会话。
 *
 * 做法：hook，参数面 UseMultiProjectSessionsParams 即完整契约；函数体逐字搬入
 * （保持源码正则断言可命中，配合 source-map 注册）。
 */
import { useCallback, useEffect, useMemo, useRef, type MutableRefObject, type Dispatch, type SetStateAction } from "react";
import { ManagedRootPayload, useResponsive } from "./appMisc";
import { rootNodeKey } from "./appPath";
import { Exchange, MultiProjectSessionGroup, SessionItem, toSessionItem } from "./appSession";
import { useActionHandlers } from "./useActionHandlers";
import { useNotificationSound } from "./useNotificationSound";
import { useExternalSessionImport } from "./useExternalSessionImport";
import { useGitActions } from "./useGitActions";
import { useGitData } from "./useGitData";
import { useProjectLifecycle } from "./useProjectLifecycle";
import { useProjectTreeWorktrees } from "./useProjectTreeWorktrees";
import { useSendMessage } from "./useSendMessage";
import { useSessionCache } from "./useSessionCache";
import { useSessionLifecycle } from "./useSessionLifecycle";
import { useSessionSearch } from "./useSessionSearch";
import { useSessionSidebarView } from "./useSessionSidebarView";
import { useSessionStreamCache } from "./useSessionStreamCache";
import { useI18n } from "../i18n";
import { protectedAPIReady } from "../services/net/api";
import { currentUser } from "../services/net/authGate";
import { NodeRetryTimer } from "../services/net/nodeRetry";
import { keepActivityTime } from "../services/session/sessionListMerge";
import { getActiveNode, getNodeById, getNodes } from "../services/net/nodeRegistry";
import { type MultiRootSessionGroup, type Session, sessionService } from "../services/session";
import { resolveGroupColor } from "../shared/sessionGroupDisplay";
import { mergeSessionItems } from "../services/session/sessionListMerge";
import { multiProjectGroupScope } from "../services/session/groupScope";
import type { SessionListWrites } from "./appSessionWrites";
import { NodeRequestFlights } from "./nodeRequestFlights";

export function currentAccountKey(): string {
  const user = currentUser();
  return JSON.stringify([user?.id || "", user?.username || ""]);
}

export type UseMultiProjectSessionsParams = {
  applyPendingToMultiProjectGroups: (groups: MultiProjectSessionGroup[], pendingByKey: Record<string, boolean>) => any;
  applyPinSnapshot: <T extends { root_id?: string; pinned_at?: string | null }>(items: T[], rootId: string,) => T[];
  boundSessionByRootRef: MutableRefObject<Record<string, string | null>>;
  bumpCacheVersion: () => any;
  currentRootIdRef: MutableRefObject<string | null>;
  currentRootNodeId: string | null;
  drawerSessionByRootRef: MutableRefObject<Record<string, SessionItem | null>>;
  getNodeIdForRoot: (rootId: string) => string | undefined;
  loadedSessionRef: ReturnType<typeof useSessionCache>["loadedSessionRef"];
  loadingSessionRef: ReturnType<typeof useSessionCache>["loadingSessionRef"];
  managedRootByIdRef: MutableRefObject<Record<string, ManagedRootPayload>>;
  managedRootByKeyRef: MutableRefObject<Record<string, ManagedRootPayload>>;
  multiProjectLoadSeqRef: MutableRefObject<number>;
  multiProjectPendingRef: MutableRefObject<Record<string, boolean>>;
  multiProjectSessionsEnabled: any;
  notifyNodeLoadFailedRef: MutableRefObject<(node: { id: string; name: string }) => void>;
  rootSessionKey: (rootId: string, sessionKey: string, nodeId?: string) => any;
  scopedRootKey: (rootId: string) => string;
  selectRootNode: (rootId: string, nodeId?: string) => any;
  selectedSessionByRootRef: MutableRefObject<Record<string, string | null>>;
  selectedSessionRef: MutableRefObject<SessionItem | null>;
  sessionCacheRef: ReturnType<typeof useSessionCache>["sessionCacheRef"];
  sessions: SessionItem[];
  setBoundSessionForRoot: (rootID: string | null | undefined, key: string | null) => any;
  setDrawerSessionForRoot: (rootID: string | null | undefined, session: Session | SessionItem | null) => any;
  setMultiProjectSessionGroups: Dispatch<SetStateAction<MultiProjectSessionGroup[]>>;
  setMultiProjectSessionPending: (rootID: string | null | undefined, sessionKey: string | null | undefined, pending: boolean) => any;
  setMultiProjectSessionsLoading: Dispatch<SetStateAction<boolean>>;
  setSelectedSession: Dispatch<SetStateAction<SessionItem | null>>;
  sessionWrites: SessionListWrites;
};

export function useMultiProjectSessions(params: UseMultiProjectSessionsParams) {
  const { t } = useI18n();
  const {
    applyPendingToMultiProjectGroups,
    applyPinSnapshot,
    boundSessionByRootRef,
    bumpCacheVersion,
    currentRootIdRef,
    currentRootNodeId,
    drawerSessionByRootRef,
    getNodeIdForRoot,
    loadedSessionRef,
    loadingSessionRef,
    managedRootByIdRef,
    managedRootByKeyRef,
    multiProjectLoadSeqRef,
    multiProjectPendingRef,
    multiProjectSessionsEnabled,
    notifyNodeLoadFailedRef,
    rootSessionKey,
    scopedRootKey,
    selectRootNode,
    selectedSessionByRootRef,
    selectedSessionRef,
    sessionCacheRef,
    sessions,
    setBoundSessionForRoot,
    setDrawerSessionForRoot,
    setMultiProjectSessionGroups,
    setMultiProjectSessionPending,
    setMultiProjectSessionsLoading,
    setSelectedSession,
    sessionWrites,
  } = params;

  // 节点拉失败后按退避节奏自动重拉会话组，恢复后「连不上」标记自动消失。
  const retries = useRef(new Map<string, NodeRetryTimer>());
  const latestRequests = useRef(new Map<string, number>());
  const flights = useRef(new NodeRequestFlights());
  const activeLoads = useRef(0);
  useEffect(() => () => {
    for (const timer of retries.current.values()) timer.clear();
    retries.current.clear();
    latestRequests.current.clear();
  }, []);
  const loadMultiProjectSessionGroupsRef = useRef<(node?: string) => Promise<void>>(async () => {});

  const promotePendingSessionForRoot = useCallback(
    (
      rootID: string,
      tempKey: string | undefined,
      sessionKey: string,
      fallback?: Session | null,
    ) => {
      const pendingKey = (tempKey || "").trim();
      if (!rootID || !pendingKey || !sessionKey || pendingKey === sessionKey) {
        return;
      }

      const nodeId = String((fallback as any)?._nodeId || getNodeIdForRoot(rootID) || "");
      const pendingCacheKey = rootSessionKey(rootID, pendingKey, nodeId);
      const realCacheKey = rootSessionKey(rootID, sessionKey, nodeId);
      const pendingCached = sessionCacheRef.current[pendingCacheKey];
      const realCached = sessionCacheRef.current[realCacheKey];
      const drawer = drawerSessionByRootRef.current[scopedRootKey(rootID)];
      const selected = selectedSessionRef.current;
      const selectedKey = selected?.key || selected?.session_key;
      const selectedRoot =
        (selected?.root_id as string | undefined) || currentRootIdRef.current;
      const pendingName =
        (typeof (pendingCached as any)?.name === "string" &&
        (pendingCached as any).name
          ? (pendingCached as any).name
          : "") ||
        (drawer?.key === pendingKey && typeof (drawer as any)?.name === "string"
          ? ((drawer as any).name as string)
          : "") ||
        (selectedKey === pendingKey &&
        selectedRoot === rootID &&
        typeof selected?.name === "string"
          ? selected.name
          : "") ||
        t("session.new");
      const realExchanges = Array.isArray((realCached as any)?.exchanges)
        ? ((realCached as any).exchanges as Exchange[])
        : [];
      const pendingExchanges = Array.isArray((pendingCached as any)?.exchanges)
        ? ((pendingCached as any).exchanges as Exchange[])
        : [];
      const latestReal =
        pendingCached && realCached
          ? ({
              ...(pendingCached as any),
              ...(realCached as any),
              exchanges:
                realExchanges.length > 0 ? realExchanges : pendingExchanges,
            } as Session)
          : realCached || pendingCached || fallback || drawer;
      let cacheChanged = false;

      if (pendingCached) {
        sessionCacheRef.current[realCacheKey] = {
          ...(latestReal as any),
          key: sessionKey,
          name:
            (typeof (realCached as any)?.name === "string" &&
            (realCached as any).name
              ? (realCached as any).name
              : "") || pendingName,
        } as Session;
        delete sessionCacheRef.current[pendingCacheKey];
        delete loadedSessionRef.current[pendingCacheKey];
        delete loadingSessionRef.current[pendingCacheKey];
        cacheChanged = true;
      }

      const currentNode = getNodeIdForRoot(rootID) || "";
      if (currentNode === nodeId && boundSessionByRootRef.current[scopedRootKey(rootID)] === pendingKey) {
        setBoundSessionForRoot(rootID, sessionKey);
      }
      if (currentNode === nodeId && selectedSessionByRootRef.current[scopedRootKey(rootID)] === pendingKey) {
        selectedSessionByRootRef.current[scopedRootKey(rootID)] = sessionKey;
      }
      if (currentNode === nodeId && drawer?.key === pendingKey) {
        setDrawerSessionForRoot(rootID, {
          ...(drawer as any),
          ...(latestReal as any),
          key: sessionKey,
          name:
            (typeof (latestReal as any)?.name === "string" &&
            (latestReal as any).name
              ? (latestReal as any).name
              : "") || pendingName,
        } as Session);
      }
      if (currentRootIdRef.current === rootID) {
        sessionWrites.patchItems(
          (item) => (item.key || item.session_key) === pendingKey && String(item.root_id || rootID) === rootID && String(item._nodeId || getNodeIdForRoot(rootID) || "") === nodeId,
          (item) =>
            ({
              ...(item as any),
              ...(latestReal as any),
              key: sessionKey,
              session_key: sessionKey,
              root_id: rootID,
              name:
                (typeof (latestReal as any)?.name === "string" &&
                (latestReal as any).name
                  ? (latestReal as any).name
                  : "") || pendingName,
            } as SessionItem),
        );
      }

      // pending-* 临时键换成真键时，把「在跑」这条乐观标记一起搬过去 ——
      // 唯一真相是 multiProjectPendingByKey，键不跟着搬就会在 promote 那一刻灭灯。
      if (currentNode === nodeId && multiProjectPendingRef.current[pendingCacheKey]) {
        setMultiProjectSessionPending(rootID, pendingKey, false);
        setMultiProjectSessionPending(rootID, sessionKey, true);
      }

      // pending 会话 promote 为真实会话时，同步替换右侧多项目列表中的临时条目
      setMultiProjectSessionGroups((prev) =>
        prev.map((group) => {
          if (group.rootId !== rootID || String(group._nodeId || "") !== nodeId) {
            return group;
          }
          const sessions = group.sessions.map((item) => {
            const itemKey = item.key || item.session_key;
            if (itemKey !== pendingKey) {
              return item;
            }
            return {
              ...(item as any),
              ...(latestReal as any),
              key: sessionKey,
              session_key: sessionKey,
              root_id: rootID,
              name:
                (typeof (latestReal as any)?.name === "string" &&
                (latestReal as any).name
                  ? (latestReal as any).name
                  : "") || pendingName,
            } as SessionItem;
          });
          return { ...group, sessions: mergeSessionItems(sessions, []) };
        }),
      );

      setSelectedSession((prev) => {
        const prevKey = prev?.key || prev?.session_key;
        const prevRoot =
          (prev?.root_id as string | undefined) || currentRootIdRef.current;
        if (!prev || prevKey !== pendingKey || prevRoot !== rootID || String(prev._nodeId || getNodeIdForRoot(prevRoot) || "") !== nodeId) return prev;
        return toSessionItem(rootID, {
          ...(prev as any),
          ...(latestReal as any),
          key: sessionKey,
          session_key: sessionKey,
          root_id: rootID,
          name:
            (typeof (latestReal as any)?.name === "string" &&
            (latestReal as any).name
              ? (latestReal as any).name
              : "") || pendingName,
        });
      });

      if (cacheChanged) {
        bumpCacheVersion();
      }
    },
    [rootSessionKey, setBoundSessionForRoot, setDrawerSessionForRoot, bumpCacheVersion],
  );
  const loadMultiProjectSessionGroups = useCallback(async (retryNode?: string, invalidate = false, forceTarget = false) => {
    if (!multiProjectSessionsEnabled || !protectedAPIReady()) {
      return;
    }
    const account = currentAccountKey();
    activeLoads.current++;
    setMultiProjectSessionsLoading(true);
    try {
      const nodeIdsFromNodes = getNodes()
        .map((n) => String((n as any)?.id || "").trim())
        .filter(Boolean);
      const nodeIdsFromRoots = Array.from(
        new Set(
          Object.values(managedRootByKeyRef.current as Record<string, any>)
            .map((v) => String((v as any)?._nodeId || "").trim())
            .filter(Boolean),
        ),
      );
      const nodeIds = Array.from(new Set([...nodeIdsFromNodes, ...nodeIdsFromRoots]));
      const fallback = !nodeIds.length;
      if (fallback) {
        nodeIds.push(getNodeIdForRoot(String(currentRootIdRef.current || "")) || String(getActiveNode()?.id || "").trim());
      }
      const targets = retryNode && (forceTarget || nodeIds.includes(retryNode)) ? [retryNode] : nodeIds;
      await Promise.all(targets.map(nodeId => {
        const flightKey = JSON.stringify([account, nodeId]);
        return flights.current.run(flightKey, invalidate, async () => {
        if (currentAccountKey() !== account) return;
        const seq = ++multiProjectLoadSeqRef.current;
        latestRequests.current.set(flightKey, seq);
        const nodeRetry = retries.current.get(flightKey) ?? new NodeRetryTimer();
        retries.current.set(flightKey, nodeRetry);
        const failedNids = new Set<string>();
        let allGroups: Array<MultiRootSessionGroup & { _nodeId?: string }> = [];
        try {
          const nid = nodeId;
          const result = fallback ? await sessionService.fetchMultiRootSessions() : await sessionService.fetchMultiRootSessions(0, nid);
          allGroups = result.map(group => ({ ...group, _nodeId: nodeId }));
        } catch {
          if (currentAccountKey() !== account || latestRequests.current.get(flightKey) !== seq) return;
          failedNids.add(nodeId);
          notifyNodeLoadFailedRef.current({
            id: nodeId, name: String(getNodes().find(n => n.id === nodeId)?.name || nodeId),
          });
        }
        if (currentAccountKey() !== account || latestRequests.current.get(flightKey) !== seq) return;
        const dedup = new Map<string, MultiRootSessionGroup & { _nodeId?: string }>();
        for (const g of allGroups) { const key = multiProjectGroupScope(g as any, managedRootByKeyRef.current as Record<string, any>); const prev = dedup.get(key); if (!prev || String((g as any).latestSessionTime || "") > String((prev as any).latestSessionTime || "")) dedup.set(key, g); }
        const groups = Array.from(dedup.values());
        const nextGroups = groups.map((group: MultiRootSessionGroup): MultiProjectSessionGroup => {
          const gNid = String((group as any)._nodeId || "").trim();
          const gMeta = (managedRootByKeyRef.current as Record<string, any>)[rootNodeKey(gNid, group.rootId)];
          return {
          rootId: group.rootId,
          rootName: group.rootName || gMeta?.display_name || group.rootId,
          _nodeColor: (gMeta?._nodeColor as string | undefined),
          _nodeId: (gMeta?._nodeId as string | undefined) || gNid || undefined,
          latestSessionTime: group.latestSessionTime,
          sessions: applyPinSnapshot(
            mergeSessionItems(
              [],
              [...group.items, ...group.pinnedItems]
                .map((item) => toSessionItem(group.rootId, { ...(item as any), root_id: group.rootId, _nodeId: gNid }))
                .filter((item): item is SessionItem => !!item),
            ),
            group.rootId,
          )
            .filter((item): item is SessionItem => !!item),
          totalCount: group.totalCount,
            projectRouter: ((group as any).projectRouter?.sessionKey || (group as any).project_router?.session_key) ? {
              sessionKey: String((group as any).projectRouter?.sessionKey || (group as any).project_router.session_key),
              running: (group as any).projectRouter?.running === true || (group as any).project_router?.running === true,
              awaiting: (group as any).projectRouter?.awaiting === true || (group as any).project_router?.awaiting === true,
              waiting: (group as any).projectRouter?.waiting === true || (group as any).project_router?.waiting === true,
            } : undefined,
        }});
        // C2: 按 nid::rootId 逐组合并（保留本次未返回节点的上次分组），消除整体替换造成的项目消失/穿插帧。
        // 换账户后必须清掉旧账户的分组：凡本轮**成功**拉取过的节点，其旧分组一律不得保留——
        // 空结果（该账户在此节点没有会话）同样是有效答案，不是「没拉到」。
        setMultiProjectSessionGroups((prev) => {
          if (currentAccountKey() !== account || latestRequests.current.get(flightKey) !== seq) return prev;
          const prevList = Array.isArray(prev) ? prev : [];
          const scopeOf = (g: any) => `${String(g?._nodeId || "").trim()}::${String(g?.rootId || "")}`;
          // 分组是按**空数组**重建的：服务端 payload 不带「正在回复」这条旁路真值，
          // 也不带本节点 stream 推进过的时间覆盖层。重建后必须立刻用 pending 真相表
          // 重新盖章（见末尾 applyPendingToMultiProjectGroups）—— 它同时负责组内重排，
          // 否则重拉那一刻正在跑的会话会掉回服务端 updated_at 决定的旧位置。
          const nextMap = new Map(nextGroups.map((g) => [scopeOf(g), g]));
          const ridSet = new Set(nextGroups.map((g) => String(g.rootId || "")).filter(Boolean));
          const queriedNids = new Set([nodeId]); // 本轮实际请求过的节点
          const merged: MultiProjectSessionGroup[] = [];
          const seen = new Set<string>();
          for (const g of prevList) {
            const nid = String((g as any)?._nodeId || "").trim();
            if (failedNids.has(nid)) {
              // 节点不可达：**保留旧分组是对的**（不清屏），但必须打标 ——
              // B3：断联时列表里那批会话只有骨架，正文现拉现挂。标出来让分组头显示
              // 「节点连不上」，用户才知道是那边断了，而不是这批会话坏了。
              merged.push({ ...g, _unreachable: true } as MultiProjectSessionGroup);
              continue;
            }
            const k = scopeOf(g);
            if (nextMap.has(k)) {
              const next = nextMap.get(k)!;
              const previousRows = new Map(g.sessions.map(item => [item.key || item.session_key, item]));
              const sessions = next.sessions.map(item => keepActivityTime(previousRows.get(item.key || item.session_key), item));
              const latestSessionTime = sessions.reduce<string>((value, item) =>
                Date.parse(item.updated_at || "") > (Date.parse(value || "") || 0) ? item.updated_at || value : value,
                next.latestSessionTime);
              merged.push({ ...next, latestSessionTime, sessions });
              seen.add(k);
              continue;
            }
            if (queriedNids.has(nid)) continue; // 成功拉取却未返回此分组 → 该账户下确实没有，清掉
            if (!nid && ridSet.has(String(g.rootId || ""))) continue; // 节点盲缓存组：被新数据取代
            merged.push(g);
          }
          for (const g of nextGroups) {
            const k = scopeOf(g);
            if (!seen.has(k)) {
              merged.push(g);
              seen.add(k);
            }
          }
          // direct/relay 可能指向同一个物理项目。改成逐节点提交后，必须在跨节点合并后去重。
          const physical = new Map<string, MultiProjectSessionGroup>();
          for (const group of merged) {
            const scope = multiProjectGroupScope(group, managedRootByKeyRef.current);
            const previous = physical.get(scope);
            if (!previous || (previous._unreachable && !group._unreachable) ||
                (!!previous._unreachable === !!group._unreachable &&
                 String(group.latestSessionTime || "") > String(previous.latestSessionTime || ""))) {
              physical.set(scope, group);
            }
          }
          return applyPendingToMultiProjectGroups([...physical.values()], multiProjectPendingRef.current);
        });
        if (failedNids.size > 0) {
          nodeRetry.schedule(() => { if (currentAccountKey() === account) void loadMultiProjectSessionGroupsRef.current(nodeId); });
        } else {
          nodeRetry.reset();
        }
      });
      }));
    } finally {
      activeLoads.current--;
      if (activeLoads.current === 0) {
        setMultiProjectSessionsLoading(false);
      }
    }
  }, [applyPendingToMultiProjectGroups, multiProjectSessionsEnabled]);
  loadMultiProjectSessionGroupsRef.current = loadMultiProjectSessionGroups;

  return {
    promotePendingSessionForRoot,
    loadMultiProjectSessionGroups,
    invalidateMultiProjectNode: (nodeId: string) => {
      const key = JSON.stringify([currentAccountKey(), nodeId]);
      latestRequests.current.set(key, ++multiProjectLoadSeqRef.current);
      void loadMultiProjectSessionGroups(nodeId, true, true);
    },
  };
}
