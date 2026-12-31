import { currentAccountKey } from "./useMultiProjectSessions";
import { mergeRestoredSelection } from "./mergeRestoredSelection";
import type { SessionServiceEvent, SessionWindow } from "../shared/sessionTypes";
import { sessionHistoryBlocks } from "./sessionHistoryBlocks";
import { sessionActivity } from "../shared/streamActivity";
/**
 * 会话生命周期协调器：恢复、选择和重命名留在本模块；列表加载与手动同步分别委托给同域 hook。
 * `UseSessionLifecycleParams` 是 App session core 提供的跨 hook 契约。
 */
import { useCallback, useMemo, type MutableRefObject, type Dispatch, type SetStateAction } from "react";
import { CHILD_SESSION_PAGE_SIZE, useResponsive, waitForNextPaint } from "./appMisc";
import { MainViewMode, URLState, buildDirectorySelectionKey } from "./appPath";
import { Exchange, MultiProjectSessionGroup, SessionItem, WSStatus, toSessionItem } from "./appSession";
import { useActionHandlers } from "./useActionHandlers";
import { useSessionSyncAction } from "./useSessionSyncAction";
import { useSessionListLoading } from "./useSessionListLoading";
import { useNotificationSound } from "./useNotificationSound";
import { useExternalSessionImport } from "./useExternalSessionImport";
import { useGitActions } from "./useGitActions";
import { useGitData } from "./useGitData";
import { useProjectLifecycle } from "./useProjectLifecycle";
import { useProjectTreeWorktrees } from "./useProjectTreeWorktrees";
import { useSendMessage } from "./useSendMessage";
import { useSessionCache } from "./useSessionCache";
import { useSessionSearch } from "./useSessionSearch";
import { useSessionSidebarView } from "./useSessionSidebarView";
import { useSessionSelection } from "./useSessionSelection";
import { useSessionStreamCache } from "./useSessionStreamCache";
import { useI18n } from "../i18n";
import { type FilePayload } from "../services/file";
import type { UseSessionLifecycleParams } from "./useSessionLifecycleTypes";
import { type GitDiffPayload } from "../services/git";
import { reportError } from "../services/net/error";
import { type FileEntry } from "../services/prefs/directorySort";
import { windowRequestActivityRevision, windowSelection } from "../services/session/sessionWindowFetch";
import { type Session, OPEN_SESSION_WINDOW_REUSE_MS, SESSION_WINDOW_SIZE, clearWindowedView, composeLoadedExchanges, getCachedSession, getCachedSessionList, getSessionWindow, saveCachedSessionList, sessionService, setWindowedView, syncSession } from "../services/session";
import { mergeSessionItems } from "../services/session/sessionListMerge";

export function useSessionLifecycle(params: UseSessionLifecycleParams) {
  const { t } = useI18n();
  const { isMobile } = useResponsive();
  const {
    anchorSeqRef,
    invalidateSessionRef,
    applyPendingToMultiProjectGroups,
    applyPinSnapshot,
    boundSessionByRootRef,
    bumpCacheVersion,
    clearLocalPendingForSession,
    clearSessionStale,
    currentRootId,
    currentRootIdRef,
    currentRootNodeIdRef,
    drawerSessionByRootRef,
    enforceSessionCacheBound,
    file,
    fileCursorRef,
    getNodeIdForRoot,
    isSessionStale,
    listLoadErrorAtRef,
    loadedSessionRef,
    loadingSessionRef,
    mainViewRef,
    multiProjectPendingRef,
    pluginQuery,
    replaceURLState,
    resolvePendingForSession,
    rootSessionKey,
    scopedRootKey,
    selectRootNode,
    selectedSessionByRootRef,
    selectedSessionRef,
    sessionCacheAccessRef,
    sessionCacheRef,
    sessionListAbortRef,
    sessionListLoadSeqRef,
    sessionLoadFailureRef,
    sessionSearchTargetCounterRef,
    sessions,
    setBoundSessionForRoot,
    setCurrentRootId,
    setDrawerOpenForRoot,
    setDrawerSessionForRoot,
    setFile,
    setGitDiff,
    setHasMoreSessions,
    setInteractionMode,
    setIsLeftOpen,
    setIsRightOpen,
    setMainEntries,
    setMultiProjectSessionGroups,
    setPluginQuery,
    setSelectedDir,
    setSelectedDirKey,
    setSelectedKanbanTaskId,
    setSelectedSession,
    setSelectedSessionLoading,
    sessionWrites,
    status,
    switchMainView,
  } = params;

  const restoreActiveSession = useCallback(
    async (
      rootID: string | null | undefined,
      sessionKey: string | null | undefined,
      nodeID?: string | null,
      reconnect?: SessionServiceEvent,
    ): Promise<Session | null> => {
      const account = currentAccountKey();
      const resolvedRoot = String(rootID || "");
      const resolvedKey = String(sessionKey || "");
      if (!resolvedRoot || !resolvedKey || resolvedKey.startsWith("pending-")) {
        return null;
      }
      const resolvedNodeId =
        String(nodeID || "").trim() || getNodeIdForRoot(resolvedRoot) || undefined;
      const cacheKey = rootSessionKey(resolvedRoot, resolvedKey, resolvedNodeId);
      const selection = windowSelection(resolvedRoot, resolvedKey, resolvedNodeId);
      let revision = selection?.revision;
      const owner = {};
      const isCurrent = () => currentAccountKey() === account && (loadingSessionRef.current[cacheKey] as any)?.owner === owner
        && selection === windowSelection(resolvedRoot, resolvedKey, resolvedNodeId)
        && selection?.revision === revision;
      const inflight = loadingSessionRef.current[cacheKey] as unknown as Promise<Session | null> | undefined;
      if (!reconnect && inflight && (inflight as any).selection === selection && (inflight as any).revision === revision) {
        const hit = await inflight;
        return hit;
      }
      const maxUserSeq = () => (sessionCacheRef.current[cacheKey]?.exchanges || [])
        .reduce((max, row) => row.role === "user" ? Math.max(max, row.seq || 0) : max, 0);
      let baselineActivity = sessionActivity(cacheKey)?.revision || 0;
      let baselineSeq = maxUserSeq();
      const pendingFor = (serverPending: boolean | undefined) => {
        const activity = sessionActivity(cacheKey);
        if (activity && activity.revision > baselineActivity) return activity.pending;
        if (maxUserSeq() > baselineSeq) return true;
        if (serverPending === false) {
          clearLocalPendingForSession(resolvedRoot, resolvedKey);
          return false;
        }
        return resolvePendingForSession(resolvedRoot, resolvedKey, !!serverPending);
      };
      const promise = (async (): Promise<Session | null> => {
        // A refresh wakes the current owner even if its previous request never settles.
        let wake: (() => void) | undefined;
        let refreshBaseline = { activity: baselineActivity, seq: baselineSeq };
        const onRefresh = () => {
          refreshBaseline = { activity: sessionActivity(cacheKey)?.revision || 0, seq: maxUserSeq() };
          const loading = loadingSessionRef.current[cacheKey] as any;
          if (loading?.owner === owner) loading.revision = selection?.revision;
          wake?.();
        };
        selection?.listeners.add(onRefresh);
        const commitWindow = (win: SessionWindow) => {
          baselineActivity = windowRequestActivityRevision(win) ?? baselineActivity;
          const sess: any = {
            ...(win as any).session,
            key: resolvedKey,
            session_key: resolvedKey,
          };
          const serverPending =
            typeof sess?.pending === "boolean" ? !!sess.pending : undefined;
          const pending = pendingFor(serverPending);
          const anchorAt = ++anchorSeqRef.current;
          const winExs = Array.isArray(sess.exchanges)
            ? (sess.exchanges as Exchange[])
            : [];
          // Read the live cache after the await so incoming tools survive the merge.
          const cachedBeforeSync = sessionCacheRef.current[cacheKey];
          const toCache = {
            ...sess,
            key: resolvedKey,
            // CUSTOM(G-Z): 窗口/列表回包不带 root_id（root 只是请求参数），
            // 这里不补，缓存里就是「无主」会话 —— 二次跳转时归属会退化成当前根。
            root_id: resolvedRoot,
            // 节点身份随会话走：后续 `toSessionItem` 是白名单构造器，丢了这格
            // 远端会话再被选中/重锚时就只能靠 root→node 猜测。
            _nodeId: resolvedNodeId,
            pending,
            // 加载时的唯一组装规则：服务端行并入缓存，在途时再把 seq=0 接回。
            // 判据是 `pending` —— 不在跑就没有在途内容，缓存里的 seq=0 全是残留
            // （跨多次 compact 堆起来的那种，渲染出来就是「同一段正文两遍」）。
            exchanges: composeLoadedExchanges(winExs, cachedBeforeSync?.exchanges, pending),
            // aux 同理并入：exchanges 保住历史而 exchange_aux 只剩窗口那份，
            // 那些行上的工具卡会凭空消失（历史里的 read/edit 变纯文本）。
            // 按 seq 覆盖而非拼接 —— 同一个 seq 被窗口与缓存各带一份时，
            // 拼接会把同一张卡渲染两遍（appendExchangeAuxDelta 是拼接语义，不能用）。
            exchange_aux: {
              ...((cachedBeforeSync as any)?.exchange_aux || {}),
              ...(sess.exchange_aux || {}),
            },
            blocks: sessionHistoryBlocks(cacheKey, sess, cachedBeforeSync),
            _windowMeta: win.meta,
            _anchoredAt: anchorAt,
          } as Session;
          sessionCacheRef.current[cacheKey] = toCache;
          sessionCacheAccessRef.current[cacheKey] = Date.now();
          enforceSessionCacheBound();
        };
        const commitSync = (syncResult: Awaited<ReturnType<typeof syncSession>>) => {
          let fullSession = syncResult?.session as any;
          if (!fullSession) {
            return null;
          }
          const serverPending =
            typeof (fullSession as any)?.pending === "boolean"
              ? !!(fullSession as any).pending
              : undefined;
          const pending = syncResult.failure
            ? sessionCacheRef.current[cacheKey]?.pending ?? pendingFor(undefined)
            : pendingFor(serverPending);
          // 与窗口分支同一条组装规则。syncSession 的结果来自 IDB 缓存 + 服务端增量，
          // 它不知道内存里正在流式输出的那部分 —— 必须由这里接回（实测 2026-10-06：
          // 服务端只回 15 条已落盘行，内存缓存有 376 条，其中 361 条是在途内容）。
          // 判据是 `pending`：不在跑就没有在途内容，缓存里的 seq=0 全是残留。
          fullSession = {
            ...fullSession,
            blocks: sessionHistoryBlocks(cacheKey, fullSession, sessionCacheRef.current[cacheKey]),
            exchanges: composeLoadedExchanges(
              (fullSession as any).exchanges,
              sessionCacheRef.current[cacheKey]?.exchanges,
              pending || !!syncResult.failure,
            ),
          } as Session;
          const anchorAt = ++anchorSeqRef.current;
          const anchoredExs = Array.isArray((fullSession as any)?.exchanges)
            ? ((fullSession as any).exchanges as any[])
            : [];
          const anchoredMeta = {
            total: anchoredExs.length,
            hasMore: false,
            minSeq: anchoredExs.length ? Number(anchoredExs[0]?.seq || 0) : 0,
            maxSeq: anchoredExs.length
              ? Number(anchoredExs[anchoredExs.length - 1]?.seq || 0)
              : 0,
          };
          sessionCacheRef.current[cacheKey] = {
            ...(fullSession as any),
            key: resolvedKey,
            // CUSTOM(G-Z): 同窗口分支 —— 全量 sync 回包同样不带 root_id。
            root_id: resolvedRoot,
            _nodeId: resolvedNodeId,
            pending,
            _windowMeta: anchoredMeta as any,
            _anchoredAt: anchorAt,
          } as Session;
          sessionCacheAccessRef.current[cacheKey] = Date.now();
          enforceSessionCacheBound();
        };
        try {
          setWindowedView(resolvedKey, true);
          type Snapshot = SessionWindow | Awaited<ReturnType<typeof syncSession>> | null;
          let request: Promise<Snapshot> = getSessionWindow(resolvedRoot, resolvedKey, {
            latest: SESSION_WINDOW_SIZE, openReader: "restore", reconnect,
            nodeId: resolvedNodeId,
            reuseWithinMs: OPEN_SESSION_WINDOW_REUSE_MS,
          });
          if (reconnect) revision = selection?.revision;
          let fallback = false;
          let subscribed = false;
          // Check the generation in the same continuation that commits the snapshot.
          // A refresh may win while either history request or ready is pending.
          while (true) {
            if (selection && selection.revision !== revision && selection.refresh) {
              revision = selection.revision;
              request = selection.refresh;
              baselineSeq = refreshBaseline.seq;
              baselineActivity = refreshBaseline.activity;
              fallback = false;
              setWindowedView(resolvedKey, true);
            }
            const changed = new Promise<null>(resolve => { wake = () => resolve(null); });
            const snapshot = await Promise.race([request, changed]);
            wake = undefined;
            if (selection && revision !== selection.revision && selection.refresh) continue;
            if (!isCurrent()) return null;
            if (snapshot && "failure" in snapshot && snapshot.failure?.sessionMissing) {
              invalidateSessionRef.current(resolvedRoot, resolvedKey, resolvedNodeId || "");
              return null;
            }
            if (!snapshot?.session) {
              if (fallback) {
                sessionLoadFailureRef.current[cacheKey] = { at: Date.now(), status: (snapshot && "failure" in snapshot && snapshot.failure?.status) || 0 };
                return null;
              }
              fallback = true;
              clearWindowedView(resolvedKey);
              baselineActivity = sessionActivity(cacheKey)?.revision || 0;
              baselineSeq = maxUserSeq();
              request = syncSession(resolvedRoot, resolvedKey, { nodeId: resolvedNodeId, isCurrent });
              continue;
            }
            const failure = "failure" in snapshot ? snapshot.failure : undefined;
            if (failure) {
              sessionLoadFailureRef.current[cacheKey] = { at: Date.now(), status: failure.status };
              if (failure.status === 404) return null;
            }
            if ("meta" in snapshot) commitWindow(snapshot);
            else commitSync(snapshot);
            bumpCacheVersion();
            const beforeReady = sessionActivity(cacheKey)?.revision || 0;
            if (!subscribed) {
              subscribed = true;
              await sessionService.markSessionReady(resolvedRoot, resolvedKey);
            }
            if (selection && revision !== selection.revision && selection.refresh) continue;
            if (!isCurrent()) return null;
            if (failure) return null;
            delete sessionLoadFailureRef.current[cacheKey];
            const cached = sessionCacheRef.current[cacheKey];
            const activity = sessionActivity(cacheKey);
            if (!cached) return null;
            return activity && activity.revision > beforeReady ? { ...cached, pending: activity.pending } : cached;
          }
        } finally {
          selection?.listeners.delete(onRefresh);
          wake = undefined;
        }
      })();
      loadingSessionRef.current[cacheKey] = Object.assign(promise, { selection, revision, owner }) as any;
      try {
        return await promise;
      } catch (err) {
        // CUSTOM(G-AU): 失败必须留下痕迹。原先异常原样抛出，而调用点只写 .then 不写
        // .catch —— 失败既不改状态也不留记录，和「还没加载」完全等价，下一轮依赖一变
        // 就再拉一次。404 记成永久（会话确实不存在，重试无意义），其余错误退避 5s。
        const status = (err as { status?: number } | null)?.status || 0;
        if (isCurrent()) sessionLoadFailureRef.current[cacheKey] = { at: Date.now(), status };
        return null;
      } finally {
        if (loadingSessionRef.current[cacheKey] === (promise as any)) delete loadingSessionRef.current[cacheKey];
      }
    },
    [
      bumpCacheVersion,
      clearLocalPendingForSession,
      enforceSessionCacheBound,
      resolvePendingForSession,
      rootSessionKey,
    ],
  );
  /**
   * 完成即重锚：把「某会话已结束」的权威状态（持久化窗口/块流）装回当前视图。
   *
   * `restoreActiveSession` 只替换内存缓存；选中会话必须再把 state 换成新缓存，
   * viewer 才会按 `_anchoredAt` 一次性应用，流式期间留下的 seq=0 瞬时尾巴
   * （典型就是正文之后那块思考）也才会被丢掉。序列与 `useSessionRestore` 初次
   * 加载、`useRealtimeEvents` 的 done 重放一致。
   *
   * 远端节点的 `session.done` 不会推到本节点 WS，5s 旁路轮询是唯一的完成信号，
   * 所以这条序列必须能从轮询路径到达。
   */
  const reanchorSession = useCallback(
    async (
      rootID: string,
      sessionKey: string,
      nodeID?: string | null,
    ): Promise<Session | null> => {
      const restored = await restoreActiveSession(rootID, sessionKey, nodeID);
      if (!restored) {
        return null;
      }
      const cacheKey = rootSessionKey(rootID, sessionKey);
      loadedSessionRef.current[cacheKey] = true;
      clearSessionStale(rootID, sessionKey);
      delete sessionLoadFailureRef.current[cacheKey];
      setSelectedSession((prev) => mergeRestoredSelection(
        prev, currentRootIdRef.current, rootID, sessionKey, restored, toSessionItem, nodeID,
      ));
      if (boundSessionByRootRef.current[scopedRootKey(rootID)] === sessionKey) {
        setDrawerSessionForRoot(rootID, restored);
      }
      return restored;
    },
    [
      boundSessionByRootRef,
      clearSessionStale,
      currentRootIdRef,
      loadedSessionRef,
      restoreActiveSession,
      rootSessionKey,
      scopedRootKey,
      setDrawerSessionForRoot,
      setSelectedSession,
    ],
  );
  const { syncSessionHeaderFromListItem, loadSessionsForRoot, loadChildSessionsForParent } = useSessionListLoading(params);
  const { handleSelectSession, tryShowBoundSessionForRoot } = useSessionSelection({
    ...params,
    isMobile,
    restoreActiveSession,
  });
  const handleRenameSession = useCallback(
    async (session: SessionItem, nextName: string) => {
      const sessionKey = session?.key || session?.session_key;
      const rootID =
        (session?.root_id as string | undefined) || currentRootIdRef.current;
      if (!rootID || !sessionKey) return false;

      const trimmedName = nextName.trim();
      if (!trimmedName || trimmedName === String(session?.name || "").trim()) {
        return true;
      }

      const renamed = await sessionService.renameSession(
        rootID,
        sessionKey,
        trimmedName,
        String((session as any)?._nodeId || "") || getNodeIdForRoot(rootID),
      );
      if (!renamed) {
        reportError("session.rename_failed", t("session.renameFailed"));
        return false;
      }

      sessionWrites.patchItems(
        (item) => (item.key || item.session_key) === sessionKey,
        (item) =>
          ({
            ...item,
            name: renamed.name,
            updated_at: renamed.updated_at,
          } as SessionItem),
      );

      const cacheKey = rootSessionKey(rootID, sessionKey);
      const cached = sessionCacheRef.current[cacheKey];
      if (cached) {
        sessionCacheRef.current[cacheKey] = {
          ...cached,
          name: renamed.name,
          updated_at: renamed.updated_at,
        } as Session;
      }

      if (
        (selectedSessionRef.current?.key ||
          selectedSessionRef.current?.session_key) === sessionKey
      ) {
        setSelectedSession((prev) =>
          prev
            ? ({
                ...prev,
                name: renamed.name,
                updated_at: renamed.updated_at,
              } as SessionItem)
            : prev,
        );
      }

      if (boundSessionByRootRef.current[scopedRootKey(rootID)] === sessionKey) {
        const latest = sessionCacheRef.current[cacheKey];
        if (latest) {
          setDrawerSessionForRoot(rootID, latest);
        }
      }
      setMultiProjectSessionGroups((prev) =>
        prev.map((group) =>
          group.rootId === rootID && (!(session as any)?._nodeId || (group as any)._nodeId === (session as any)?._nodeId)
            ? {
                ...group,
                sessions: group.sessions.map((item) =>
                  (item.key || item.session_key) === sessionKey
                    ? ({
                        ...item,
                        name: renamed.name,
                        updated_at: renamed.updated_at,
                      } as SessionItem)
                    : item,
                ),
              }
            : group,
        ),
      );

      bumpCacheVersion();
      return true;
    },
    [bumpCacheVersion, rootSessionKey, setDrawerSessionForRoot],
  );
  const { handleSyncSession } = useSessionSyncAction(params);

  return {
    restoreActiveSession,
    reanchorSession,
    syncSessionHeaderFromListItem,
    loadSessionsForRoot,
    loadChildSessionsForParent,
    handleSelectSession,
    tryShowBoundSessionForRoot,
    handleRenameSession,
    handleSyncSession,
  };
}
