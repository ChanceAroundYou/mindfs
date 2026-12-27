import { RootProgress, sessionRootsChanged, type RootLoadOptions } from "./startupRoots";
/**
 * 托管根读取/刷新协调器；根作用域清理与载荷并发请求仍在此，根 ID 重映射由 useManagedRootRename 负责。
 * `UseManagedRootsParams` 保持 App project-management 层的共享参数契约。
 */
import { useCallback, useRef } from "react";
import { ManagedRootPayload, indexManagedRoots, managedDirAddErrorMessage, managedRootsForIds, mapManagedRootsToEntries, useResponsive } from "./appMisc";
import { URLState, comparableManagedRootPath, readURLState, rootNodeKey } from "./appPath";
import { MultiProjectSessionGroup, PendingSend, SessionItem, SessionQueueItem, SlashCommandResult } from "./appSession";
import { LAST_ROOT_NODE_STORAGE_KEY, LAST_ROOT_STORAGE_KEY, PLUGIN_QUERY_STORAGE_PREFIX, accountScopedKey, loadLastRootId, loadLastRootNodeId, persistFileScrollPositions, removeLocalStorageByPrefix } from "./appStorage";
import { type ActionHandlers, useActionHandlers } from "./useActionHandlers";
import { useNotificationSound } from "./useNotificationSound";
import { useExternalSessionImport } from "./useExternalSessionImport";
import { useGitActions } from "./useGitActions";
import { useGitData } from "./useGitData";
import { useMultiProjectSessions } from "./useMultiProjectSessions";
import { useProjectLifecycle } from "./useProjectLifecycle";
import { useProjectTreeWorktrees } from "./useProjectTreeWorktrees";
import { useSendMessage } from "./useSendMessage";
import { loadNodeManagedRoots, reportNodeLoadFailures, syncNodeTableHealth, type NodeLoadFailure } from "./managedRootNodeHealth";
import { useSessionArchive } from "./useSessionArchive";
import { useSessionCache } from "./useSessionCache";
import { useSessionLifecycle } from "./useSessionLifecycle";
import { useSessionSearch } from "./useSessionSearch";
import { useSessionSidebarView } from "./useSessionSidebarView";
import { useSessionStreamCache } from "./useSessionStreamCache";
import { useI18n } from "../i18n";
import { clearFileCacheForRoot } from "../services/file";
import { clearGitHistoryCache } from "../services/git";
import { protectedJSON as apiProtectedJSON } from "../services/net/api";
import { appPath } from "../services/net/base";
import { type BootstrapState, bootstrapService } from "../services/net/bootstrap";
import { reportError } from "../services/net/error";
import { getNodes, migrateLegacySingleBase } from "../services/net/nodeRegistry";
import { publishRootNodeMap } from "./rootNodeMapOwner";
import { type FileEntry } from "../services/prefs/directorySort";
import { clearCachedSessionsForRoot } from "../services/session";
import { useNodeRetry } from "../hooks/useNodeRetry";
import { scopeKey } from "../shared/scope";
import { useManagedRootRename } from "./useManagedRootRename";
import type { UseManagedRootsParams } from "./useManagedRootsTypes";
export type { UseManagedRootsParams } from "./useManagedRootsTypes";

export function useManagedRoots(params: UseManagedRootsParams) {
  const { t } = useI18n();
  const {
    actionHandlersRef,
    bootstrapState,
    boundSessionByRootRef,
    bumpCacheVersion,
    cancelRequestedBySessionRef,
    currentRootIdRef,
    currentRootNodeIdRef,
    drawerOpenByRootRef,
    drawerSessionByRootRef,
    entriesByPathRef,
    file,
    fileScrollPositionsRef,
    getNodeIdForRoot,
    invalidTreeCacheKeysRef,
    loadMultiProjectSessionGroups,
    loadedSessionRef,
    loadingSessionRef,
    managedRootByIdRef,
    managedRootByKeyRef,
    managedRootIdsRef,
    managedRootsRequestRef,
    multiProjectPendingRef,
    multiProjectSessionsEnabled,
    nodeLoadFailuresRef,
    notifiedNodeFailuresRef,
    notifyNodeLoadFailedRef,
    optimisticDequeuedIdsRef,
    pendingBySessionRef,
    pendingRequestRef,
    pluginQuery,
    pluginsLoadedByRootRef,
    pluginsLoadingByRootRef,
    pluginsTrustPendingByRootRef,
    queueFrozenBySessionRef,
    queuedMessagesBySessionRef,
    refreshMultiProjectReplyingSessions,
    replaceURLState,
    scopedRootKey,
    selectedSessionByRootRef,
    sessionCacheRef,
    setActiveBoundSessionKey,
    setCurrentRootId,
    setCurrentSession,
    setDirectorySortOverrides,
    setEntriesByPath,
    setFile,
    setGitHistoryExpandedByRoot,
    setGitStatusExpandedByRoot,
    setInteractionMode,
    setIsDrawerOpen,
    setMainEntries,
    setManagedRootIds,
    setMultiProjectPendingByKey,
    setMultiProjectSessionGroups,
    setQueueVersion,
    setRootEntries,
    setSelectedDir,
    setSelectedDirKey,
    setSelectedSession,
    setSelectedSessionLoading,
    sessionWrites,
    setSlashCommandResults,
    staleSessionKeysRef,
    suppressedAutoBindSessionByRootRef,
  } = params;

  // 节点拉取失败后按退避节奏自动重跑，恢复后离线标记随之清掉；只在仍有失败时排期。
  const nodeRetry = useNodeRetry();
  const refreshManagedRootsRef = useRef<() => Promise<void>>(async () => {});

  const clearRootScopedClientState = useCallback((rootID: string, options?: { removeLastRoot?: boolean }) => {
    const root = String(rootID || "").trim();
    if (!root) {
      return;
    }
    const sessionPrefix = `${root}::`;
    const treePrefix = `${root}:`;

    const deleteRecordKeys = <T,>(record: Record<string, T>, predicate: (key: string) => boolean) => {
      for (const key of Object.keys(record)) {
        if (predicate(key)) {
          delete record[key];
        }
      }
    };
    const deleteSessionRecordKeys = <T,>(record: Record<string, T>) => {
      deleteRecordKeys(record, (key) => key.startsWith(sessionPrefix));
    };

    clearGitHistoryCache(root);
    clearFileCacheForRoot(root);
    void clearCachedSessionsForRoot(root, getNodeIdForRoot(root));

    delete boundSessionByRootRef.current[scopedRootKey(root)];
    delete suppressedAutoBindSessionByRootRef.current[scopedRootKey(root)];
    delete drawerSessionByRootRef.current[scopedRootKey(root)];
    delete selectedSessionByRootRef.current[scopedRootKey(root)];
    delete drawerOpenByRootRef.current[scopedRootKey(root)];
    delete pluginsLoadedByRootRef.current[scopedRootKey(root)];
    delete pluginsLoadingByRootRef.current[scopedRootKey(root)];
    delete pluginsTrustPendingByRootRef.current[scopedRootKey(root)];

    deleteSessionRecordKeys(sessionCacheRef.current);
    deleteSessionRecordKeys(loadedSessionRef.current);
    deleteSessionRecordKeys(loadingSessionRef.current);
    deleteSessionRecordKeys(pendingBySessionRef.current);
    deleteSessionRecordKeys(queuedMessagesBySessionRef.current);
    deleteSessionRecordKeys(queueFrozenBySessionRef.current);
    deleteSessionRecordKeys(cancelRequestedBySessionRef.current);
    deleteSessionRecordKeys(pendingRequestRef.current);
    deleteRecordKeys(optimisticDequeuedIdsRef.current, (key) => key.startsWith(sessionPrefix));
    staleSessionKeysRef.current = new Set(
      Array.from(staleSessionKeysRef.current).filter((key) => !key.startsWith(sessionPrefix)),
    );

    deleteRecordKeys(entriesByPathRef.current, (key) => key === root || key.startsWith(treePrefix));
    setEntriesByPath((prev) => {
      const next = { ...prev };
      deleteRecordKeys(next, (key) => key === root || key.startsWith(treePrefix));
      return next;
    });
    invalidTreeCacheKeysRef.current = new Set(
      Array.from(invalidTreeCacheKeysRef.current).filter(
        (key) => key !== root && !key.startsWith(treePrefix),
      ),
    );

    setGitStatusExpandedByRoot((prev) => {
      const scoped = scopedRootKey(root);
      if (!(scoped in prev)) return prev;
      const next = { ...prev };
      delete next[scoped];
      return next;
    });
    setGitHistoryExpandedByRoot((prev) => {
      const scoped = scopedRootKey(root);
      if (!(scoped in prev)) return prev;
      const next = { ...prev };
      delete next[scoped];
      return next;
    });
    setDirectorySortOverrides((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const key of Object.keys(next)) {
        if (key === root || key.startsWith(treePrefix)) {
          delete next[key];
          changed = true;
        }
      }
      return changed ? next : prev;
    });
    setMultiProjectPendingByKey((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const key of Object.keys(next)) {
        if (key.startsWith(sessionPrefix)) {
          delete next[key];
          changed = true;
        }
      }
      return changed ? next : prev;
    });
    setMultiProjectSessionGroups((prev) => {
      const next = prev.filter((group) => group.rootId !== root);
      return next.length === prev.length ? prev : next;
    });
    multiProjectPendingRef.current = Object.fromEntries(
      Object.entries(multiProjectPendingRef.current).filter(([key]) => !key.startsWith(sessionPrefix)),
    );
    setSlashCommandResults((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const key of Object.keys(next)) {
        if (key.startsWith(sessionPrefix)) {
          delete next[key];
          changed = true;
        }
      }
      return changed ? next : prev;
    });

    deleteRecordKeys(fileScrollPositionsRef.current, (key) => key.startsWith(sessionPrefix));
    persistFileScrollPositions(fileScrollPositionsRef.current);
    removeLocalStorageByPrefix(`${PLUGIN_QUERY_STORAGE_PREFIX}${root}:`);
    if (
      options?.removeLastRoot === true &&
      typeof window !== "undefined" &&
      window.localStorage.getItem(accountScopedKey(LAST_ROOT_STORAGE_KEY)) === root
    ) {
      window.localStorage.removeItem(accountScopedKey(LAST_ROOT_STORAGE_KEY));
      window.localStorage.removeItem(accountScopedKey(LAST_ROOT_NODE_STORAGE_KEY));
    }

    bumpCacheVersion();
    setQueueVersion((value) => value + 1);
  }, [bumpCacheVersion]);
  const progressRef = useRef<RootProgress | null>(null);
  const loadManagedRootPayloads = useCallback(async (opts?: RootLoadOptions) => {
    if (bootstrapService.snapshot().phase !== "ready") {
      return null;
    }
    if (!opts?.force && managedRootsRequestRef.current) {
      progressRef.current?.observe(opts?.onNode);
      return managedRootsRequestRef.current;
    }
    const progress = progressRef.current = new RootProgress();
    progress.observe(opts?.onNode);
    const request = (async () => {
      nodeLoadFailuresRef.current = [];
      try {
        try { migrateLegacySingleBase(); } catch {}
        // 冷启动时 getNodes() 首屏只有 local，需等待服务端节点同步后再取全量。
        await syncNodeTableHealth(opts?.force);
        const nodes = getNodes();
        const targets = nodes;
        if (!targets.length) {
          const dirs = await apiProtectedJSON<ManagedRootPayload[]>(appPath("/api/dirs"));
          return Array.isArray(dirs) ? dirs : [];
        }
        const nodeFailures: NodeLoadFailure[] = [];
        // 跨机器也带 user=（用户名，见 base.ts）：对方按用户名解析到它本地的账户，
        // 取到的确实是「我的」数据，不再是它主账户的回落。
        // 对方没有这个账户时服务端回 **200 空列表**（不是 404）——所以这里没有
        // 缺账户的特殊分支：空就是空，节点照常显示，只是没有项目。
        const results = await Promise.all(targets.map(async (n) => {
          const roots = await loadNodeManagedRoots(n, nodeFailures);
          if (progressRef.current === progress) progress.report(n.id, roots);
          return roots;
        }));
        nodeLoadFailuresRef.current = nodeFailures;
        const flat = results.flat() as ManagedRootPayload[];
        const seen = new Set<string>();
        const deduped: ManagedRootPayload[] = [];
        for (const d of flat) { const id = String((d as any).id || ""); const nid = String((d as any)._nodeId || ""); const key = `${nid}::${id}`; if (!id || seen.has(key)) continue; seen.add(key); deduped.push(d); }
        return deduped;
      } catch {
        return null;
      }
    })().finally(() => {
      if (progressRef.current !== progress) return;
      progressRef.current = null;
      managedRootsRequestRef.current = null;
    });
    managedRootsRequestRef.current = request;
    return request;
  }, [bootstrapState.phase]);
  const refreshManagedRoots = useCallback(async () => {
    const dirs = await loadManagedRootPayloads();
    if (!dirs) {
      return;
    }
    // 抓取失败的节点：提示 + 给重试入口。恢复后清掉记录，下次再失败能重新提示。
    reportNodeLoadFailures(
      nodeLoadFailuresRef.current, notifiedNodeFailuresRef.current, notifyNodeLoadFailedRef.current,
      nodeRetry, () => { void refreshManagedRootsRef.current(); },
    );
    const nextDirs = Array.isArray(dirs) ? dirs : [];
    const nextRootIds = nextDirs.map((dir) => dir.id).filter(Boolean);
    const nextRootIdSet = new Set(nextRootIds);
    const previousRootById = managedRootByIdRef.current;
    const indexed = indexManagedRoots(nextDirs as ManagedRootPayload[]);
    const nextRootById = indexed.byId;
    for (const rootID of Object.keys(previousRootById)) {
      // 判「这个项目还在不在」要看全集：byId 只装唯一归属，同名项目（fn/pc 都有
      // `docs`）在那里查不到，用 byId 判会把它们当成「已删除」→ 每刷新一次就清空
      // 当前项目的选中/绑定/缓存。
      if (!nextRootIdSet.has(rootID)) {
        clearRootScopedClientState(rootID, { removeLastRoot: true });
      }
    }
    for (const rootID of nextRootIds) {
      const previousPath = comparableManagedRootPath(previousRootById[rootID]?.root_path);
      const nextPath = comparableManagedRootPath(nextRootById[rootID]?.root_path);
      if (previousPath && nextPath && previousPath !== nextPath) {
        clearRootScopedClientState(rootID);
      }
    }
    const previousByKey = managedRootByKeyRef.current;
    managedRootByKeyRef.current = (() => {
      // 全量替换，但保留本轮拉取失败的节点：那些项目还在，只是这台机器暂时连不上，
      // 把它们的条目一起删掉 = 工作台/文件树里「PC 的项目凭空消失」。
      const failedIds = new Set(nodeLoadFailuresRef.current.map((f) => String(f.id || "")));
      const preserved: Record<string, ManagedRootPayload> = {};
      for (const [key, entry] of Object.entries(managedRootByKeyRef.current || {})) {
        const nid = String((entry as any)?._nodeId || "").trim();
        if (nid && failedIds.has(nid)) preserved[key] = entry as ManagedRootPayload;
      }
      return { ...preserved, ...indexed.byKey };
    })();
    // D2: 保留当前选中根的 bare 槽位，避免同名项目被本地蓝覆盖（瞬时全蓝根因）
    {
      const rid = String(currentRootIdRef.current || "").trim();
      const curNid = String(currentRootNodeIdRef.current || "").trim();
      if (rid && curNid) {
        const scoped = scopeKey(curNid, rid);
        const keep = (indexed.byKey as any)[scoped] || (managedRootByKeyRef.current as any)[scoped];
        if (keep) nextRootById[rid] = keep;
      }
    }
    managedRootByIdRef.current = nextRootById;
    // 传完整索引：归属表要知道「这个 id 到底有几台机器有」，只传 byId 会把
    // 同名项目误判成唯一归属。
    publishRootNodeMap(managedRootByKeyRef.current as Record<string, any>);
    if (multiProjectSessionsEnabled && sessionRootsChanged(previousByKey, managedRootByKeyRef.current)) {
      void refreshMultiProjectReplyingSessions();
      void loadMultiProjectSessionGroups(undefined, Object.keys(previousByKey).length > 0);
    }

    managedRootIdsRef.current = new Set(nextRootIds);
    setManagedRootIds(nextRootIds);
    setRootEntries(mapManagedRootsToEntries(nextDirs));
    Object.keys(selectedSessionByRootRef.current).forEach((rootID) => {
      if (!nextRootIds.includes(rootID)) {
        delete selectedSessionByRootRef.current[scopedRootKey(rootID)];
      }
    });

    if (nextRootIds.length === 0) {
      setCurrentRootId(null);
      setSelectedDir(null);
      setSelectedDirKey(null);
      setMainEntries([]);
      setFile(null);
      setSelectedSession(null);
      setSelectedSessionLoading(false);
      sessionWrites.clearPage();
      setCurrentSession(null);
      setActiveBoundSessionKey(null);
      selectedSessionByRootRef.current = {};
      setInteractionMode("main");
      setIsDrawerOpen(false);
      replaceURLState({
        root: "",
        file: "",
        session: "",
        cursor: 0,
        pluginQuery: {},
      });
      return;
    }

    const currentRoot = currentRootIdRef.current;
    if (currentRoot && nextRootIds.includes(currentRoot)) {
      return;
    }

    // CUSTOM(G-ST): URL 已明确给出 root+session 时，深链初始化自己会绑定节点；
    // last-root 回退不能抢在它前面把地址栏改回上次项目，否则会话根本来不及加载。
    const url = readURLState();
    if (url.session && url.root && nextRootIds.includes(url.root)) {
      currentRootIdRef.current = url.root;
      currentRootNodeIdRef.current = url.node || String(currentRootNodeIdRef.current || "");
      return;
    }

    const lastRoot = loadLastRootId();
    const lastNode = loadLastRootNodeId();
    const nextRoot =
      lastRoot && nextRootIds.includes(lastRoot) ? lastRoot : nextRootIds[0];
    const preferredDir =
      nextDirs.find(
        (d) => d.id === nextRoot && (!lastNode || (d as any)._nodeId === lastNode),
      ) ||
      nextDirs.find((d) => d.id === nextRoot);
    await actionHandlersRef.current.open_dir({
      path: nextRoot,
      root: nextRoot,
      preservePluginQuery: true,
      isRoot: true,
      nodeId: (preferredDir as any)?._nodeId || undefined,
    });
  }, [
    clearRootScopedClientState,
    loadManagedRootPayloads,
    loadMultiProjectSessionGroups,
    multiProjectSessionsEnabled,
    refreshMultiProjectReplyingSessions,
    replaceURLState,
  ]);
  const { applyManagedRootRename } = useManagedRootRename(params);
  const handleRenameCurrentRoot = useCallback(
    async (nextName: string) => {
      const rootID = currentRootIdRef.current;
      const trimmedName = String(nextName || "").trim();
      if (!rootID || !trimmedName) {
        return false;
      }
      const currentDisplayName = String((managedRootByIdRef.current[rootID] as any)?.display_name || managedRootByIdRef.current[rootID]?.id || "").trim();
      if (trimmedName === currentDisplayName) {
        return true;
      }
      try {
        const renamed = await apiProtectedJSON<ManagedRootPayload>(
          appPath(`/api/dirs/${encodeURIComponent(rootID)}/display-name`),
          {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ display_name: trimmedName }),
          },
        );
        // Display-name rename never changes id/path: patch local map in place via refresh; keep compatibility with physical rename helper
        if (String(renamed?.id || "").trim() && String(renamed.id).trim() !== rootID) {
          applyManagedRootRename(rootID, renamed);
          await actionHandlersRef.current.open_dir({
            path: renamed.id,
            root: renamed.id,
            isRoot: true,
            forceDirectory: true,
          });
        } else {
          // Same id: merge display_name in place without shuffling per-root caches (session keys stay valid)
          const merged = { ...(managedRootByIdRef.current[rootID] || {} as ManagedRootPayload), ...(renamed || {}), id: rootID } as ManagedRootPayload;
          const nextById = { ...managedRootByIdRef.current, [rootID]: merged };
          managedRootByIdRef.current = nextById as Record<string, ManagedRootPayload>;
          const renameNid = String((merged as any)._nodeId || "").trim();
          if (renameNid) managedRootByKeyRef.current[rootNodeKey(renameNid, rootID)] = merged;
          publishRootNodeMap(managedRootByKeyRef.current as Record<string, any>);
          const ids = Array.from(managedRootIdsRef.current);
          // 从完整索引重建：byId 只剩唯一归属，拿它重建会把同名项目里另一台的那份弄丢
          setRootEntries(mapManagedRootsToEntries(managedRootsForIds(ids, managedRootByKeyRef.current)));
          setMultiProjectSessionGroups((prev) =>
            prev.map((g) =>
              g.rootId === rootID
                ? { ...g, rootName: String((merged as any)?.display_name || (merged as any)?.id || g.rootName || rootID) }
                : g,
            ),
          );
        }
        return true;
      } catch (err) {
        reportError(
          "root.rename_failed",
          managedDirAddErrorMessage(err, t("root.renameProjectFailed"), t),
        );
        return false;
      }
    },
    [applyManagedRootRename, t],
  );

  refreshManagedRootsRef.current = refreshManagedRoots;

  return {
    clearRootScopedClientState,
    loadManagedRootPayloads,
    refreshManagedRoots,
    applyManagedRootRename,
    handleRenameCurrentRoot,
  };
}
