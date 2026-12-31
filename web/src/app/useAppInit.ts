import { beginNavigationRestore, endNavigationRestore } from "../services/platform/backNavigation";
import { warmSession } from "./warmSession";
import { verifiedSessionTarget, type RootLoadOptions } from "./startupRoots";
import React, {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import {
  bootstrapService,
  type BootstrapState,
} from "../services/net/bootstrap";
import { reportError } from "../services/net/error";
import { getRootNodeId, setRootNodeId } from "../services/net/rootNode";
import { publishRootNodeMap } from "./rootNodeMapOwner";
import { buildMatchInputFromPath, buildMessageWithViewContext, hasExplicitFileContext, indexManagedRoots, inferReadModeFromPlugin, managedDirAddErrorMessage, mapManagedRootsToEntries, normalizeUpdateState, shouldShowUpdateButton, toPluginInput, updateButtonLabel, updateSummaryText, useResponsive, waitForNextPaint } from "./appMisc";
import { basenameOfPath, buildDirectorySelectionKey, buildFileScrollKey, buildURLSearch, comparableManagedRootPath, dirnameOfPath, isDirectorySortMode, joinDisplayPath, normalizeCursor, normalizePath, parentDirsOfFile, parseFileLocation, parsePluginQuery, readURLState, relativeDisplayPathFromRoot, rootNodeKey } from "./appPath";
import { accountScopedKey, loadGitDiffSideBySide, loadLastRootId, loadLastRootNodeId, loadMobileEnterKeySends, loadPersistedFileScrollPositions, loadPersistedPluginQuery, loadSidebarsSwapped, loadTaskCreateWorktreePreference, persistFileScrollPositions, persistPluginQuery, removeLocalStorageByPrefix, saveTaskCreateWorktreePreference } from "./appStorage";
import type { Dispatch, SetStateAction, RefObject } from "react";
import {
  DEFAULT_DIRECTORY_SORT_MODE,
  type DirectorySortMode,
  type FileEntry,
} from "../services/prefs/directorySort";
import { APP_DOCUMENT_TITLE, AppProps, CHILD_SESSION_PAGE_SIZE, ManagedRootPayload, SESSION_PAGE_SIZE } from "./appMisc";
import { MainViewMode, URLState } from "./appPath";
import { useActionHandlers, type ActionHandlers } from "./useActionHandlers";
import { useI18n } from "../i18n";

export interface useAppInitParams {
  actionHandlersRef: RefObject<ActionHandlers>;
  bootstrapService: typeof bootstrapService;
  bootstrapState: BootstrapState;
  didInitRef: RefObject<boolean>;
  ensurePluginsLoaded: (rootId: string) => Promise<void>;
  handleSelectSessionRef: RefObject<((session: any, options?: { preserveTaskSelection?: boolean; preserveMainView?: boolean; urlNode?: string | null; } | undefined) => Promise<void>) | null>;
  indexManagedRoots: typeof indexManagedRoots;
  loadLastRootId: typeof loadLastRootId;
  loadLastRootNodeId: typeof loadLastRootNodeId;
  currentRootIdRef: RefObject<string | null>;
  currentRootNodeIdRef: RefObject<string | null>;
  loadManagedRootPayloads: (opts?: RootLoadOptions) => Promise<ManagedRootPayload[] | null>;
  loadMultiProjectSessionGroups: () => Promise<void>;
  loadSessionsForRoot: (rootID: string, options?: { beforeTime?: string | undefined; afterTime?: string | undefined; replace?: boolean | undefined; force?: boolean | undefined; } | undefined) => Promise<void>;
  managedRootByIdRef: RefObject<Record<string, ManagedRootPayload>>;
  managedRootByKeyRef: RefObject<Record<string, ManagedRootPayload>>;
  managedRootIdsRef: RefObject<Set<string>>;
  mapManagedRootsToEntries: typeof mapManagedRootsToEntries;
  multiProjectSessionsEnabled: true;
  readURLState: typeof readURLState;
  refreshTreeDir: (rootID: string, dirPath: string, syncMain: boolean) => Promise<void>;
  reportError: typeof reportError;
  selectRootNode: (rootId: string, nodeId?: string | undefined) => void;
  setCurrentRootId: Dispatch<SetStateAction<string | null>>;
  setManagedRootIds: Dispatch<SetStateAction<string[]>>;
  setPluginQuery: Dispatch<SetStateAction<Record<string, string>>>;
  setRootEntries: Dispatch<SetStateAction<FileEntry[]>>;
  publishRootNodeMap: typeof publishRootNodeMap;
  showBoundSessionOrRootDir: (rootID: string, options?: { pluginQuery?: Record<string, string> | undefined; closeLeftSidebar?: boolean | undefined; loadSessionsOnRestore?: boolean | undefined; suppressTreeExpand?: boolean | undefined; } | undefined) => Promise<void>;
  switchMainView: (mode: MainViewMode) => void;
  t: ReturnType<typeof useI18n>["t"];
  useEffect: typeof useEffect;
}

export function useAppInit(params: useAppInitParams) {
  const actionHandlersRef = params.actionHandlersRef;
  const bootstrapService = params.bootstrapService;
  const bootstrapState = params.bootstrapState;
  const didInitRef = params.didInitRef;
  const ensurePluginsLoaded = params.ensurePluginsLoaded;
  const handleSelectSessionRef = params.handleSelectSessionRef;
  const indexManagedRoots = params.indexManagedRoots;
  const loadLastRootId = params.loadLastRootId;
  const loadLastRootNodeId = params.loadLastRootNodeId;
  const loadManagedRootPayloads = params.loadManagedRootPayloads;
  const loadMultiProjectSessionGroups = params.loadMultiProjectSessionGroups;
  const loadSessionsForRoot = params.loadSessionsForRoot;
  const managedRootByIdRef = params.managedRootByIdRef;
  const managedRootByKeyRef = params.managedRootByKeyRef;
  const managedRootIdsRef = params.managedRootIdsRef;
  const mapManagedRootsToEntries = params.mapManagedRootsToEntries;
  const multiProjectSessionsEnabled = params.multiProjectSessionsEnabled;
  const readURLState = params.readURLState;
  const refreshTreeDir = params.refreshTreeDir;
  const reportError = params.reportError;
  const selectRootNode = params.selectRootNode;
  const setCurrentRootId = params.setCurrentRootId;
  const setManagedRootIds = params.setManagedRootIds;
  const setPluginQuery = params.setPluginQuery;
  const setRootEntries = params.setRootEntries;
  const publishRootNodeMap = params.publishRootNodeMap;
  const showBoundSessionOrRootDir = params.showBoundSessionOrRootDir;
  const switchMainView = params.switchMainView;
  const t = params.t;
  const useEffect = params.useEffect;

  const restored = useRef(false);
  useEffect(() => {
    if (didInitRef.current) {
      return;
    }
    didInitRef.current = true;
    let cancelled = false;
    let settled = false;
    void (async () => {
      try {
        const bootstrap = await bootstrapService.start();
        if (bootstrap.phase !== "ready") {
          didInitRef.current = false;
          return;
        }
        if (cancelled) return;
        const initial = readURLState();
        const startupNode = String(initial.node || loadLastRootNodeId() || "").trim();
        const startupRoot = String(initial.root || loadLastRootId() || "").trim();
        const earlyRoots = new Map<string, ManagedRootPayload[]>();
        let earlyPresented = false;
        const presentDefaultWorkspace = (node: string, roots: ManagedRootPayload[]) => {
          if (cancelled || earlyPresented || initial.session || initial.file || initial.task || initial.router) return;
          if (startupNode && node !== startupNode) return;
          earlyRoots.set(node, roots);
          const available = earlyRoots.get(node) || [];
          const preferred = available.find((root) => root.id === startupRoot) || available[0];
          if (!preferred) return;
          earlyPresented = true;
          const indexed = indexManagedRoots(available);
          managedRootByKeyRef.current = indexed.byKey;
          managedRootByIdRef.current = indexed.byId;
          publishRootNodeMap(managedRootByKeyRef.current as Record<string, any>);
          managedRootIdsRef.current = new Set(available.map((root) => root.id));
          setManagedRootIds(available.map((root) => root.id));
          setRootEntries(mapManagedRootsToEntries(available));
          params.currentRootIdRef.current = preferred.id;
          params.currentRootNodeIdRef.current = node;
          selectRootNode(preferred.id, node);
          setCurrentRootId(preferred.id);
          setPluginQuery(initial.pluginQuery);
          void showBoundSessionOrRootDir(preferred.id, {
            pluginQuery: initial.pluginQuery,
            loadSessionsOnRestore: true,
          }).catch((err) => {
            if (!cancelled) reportError("app.init_failed", String(err));
          });
        };
        const dirs = await loadManagedRootPayloads({
          preferredNode: startupNode || undefined,
          onNode(node, roots) {
            presentDefaultWorkspace(node, roots);
            if (cancelled || restored.current || !handleSelectSessionRef.current) return;
            const target = verifiedSessionTarget(initial, readURLState(), node, roots);
            if (!target) return;
            // Only select the verified target. Publish ownership after all nodes settle.
            restored.current = true;
            const selection = warmSession(target.id, initial.session, node);
            selectRootNode(target.id, node);
            params.currentRootIdRef.current = target.id;
            setCurrentRootId(target.id);
            setPluginQuery(initial.pluginQuery);
            switchMainView("chat");
            beginNavigationRestore();
            const opening = handleSelectSessionRef.current({
              key: initial.session, session_key: initial.session, root_id: target.id, _nodeId: node, _startupOpen: selection,
            }, { preserveMainView: true, urlNode: node, preserveTaskSelection: !!readURLState().task });
            endNavigationRestore();
            void opening.catch((err) => {
              if (!cancelled) reportError("app.init_failed", String(err));
            });
          },
        });
        if (cancelled) return;
        if (!dirs?.length) {
          if (initial.session && !restored.current && readURLState().session === initial.session) {
            switchMainView("workspace");
          }
          return;
        }
        const nextDirs = dirs as ManagedRootPayload[];
        const ids = nextDirs.map((d) => d.id);
        const indexed = indexManagedRoots(nextDirs);
        managedRootByKeyRef.current = indexed.byKey;
        managedRootByIdRef.current = indexed.byId;
        publishRootNodeMap(managedRootByKeyRef.current as Record<string, any>);
        managedRootIdsRef.current = new Set(ids);
        setManagedRootIds(ids);
        setRootEntries(mapManagedRootsToEntries(nextDirs));
        if (earlyPresented) {
          if (multiProjectSessionsEnabled) void loadMultiProjectSessionGroups();
          return;
        }
        const urlState = readURLState();
        if (restored.current || urlState.session !== initial.session ||
            urlState.root !== initial.root || urlState.node !== initial.node) {
          const rid = params.currentRootIdRef.current;
          const nid = params.currentRootNodeIdRef.current;
          if (rid && nid) {
            const selected = indexed.byKey[rootNodeKey(nid, rid)];
            if (selected) indexed.byId[rid] = selected;
          }
          if (multiProjectSessionsEnabled) void loadMultiProjectSessionGroups();
          return;
        }
        const lastRoot = loadLastRootId();
        const lastNode = loadLastRootNodeId();
        const urlNode = String(urlState.node || "");
        const nodeHint = urlNode || lastNode || "";
        const preferredRoot =
          urlState.root && ids.includes(urlState.root)
            ? urlState.root
            : lastRoot && ids.includes(lastRoot)
              ? lastRoot
              : ids[0];
        const preferredDir =
          nextDirs.find(
            (d) => d.id === preferredRoot && (!nodeHint || (d as any)._nodeId === nodeHint),
          ) ||
          nextDirs.find((d) => d.id === preferredRoot);
        const owner = (preferredDir as (ManagedRootPayload & { _nodeId?: string }) | undefined)?._nodeId;
        let selection;
        if (urlState.session && urlState.root === preferredRoot && owner && (!urlNode || urlNode === owner)) {
          selection = warmSession(preferredRoot, urlState.session, owner);
        }
        setCurrentRootId(preferredRoot);
        selectRootNode(
          preferredRoot,
          urlNode || (preferredDir as any)?._nodeId || undefined,
        );
        // 初始化竞态兜底：refs 就绪后补一次多项目会话加载，覆盖首屏早期空/回退 _nodeId 批次
        if (multiProjectSessionsEnabled) {
          void loadMultiProjectSessionGroups();
        }
        setPluginQuery(urlState.pluginQuery);
        if (urlState.session) {
          // 有明确的会话 id：直接进那个对话。抢在 handleSelectSession 之前切，
          // 否则它要等缓存/网络回来才切，中间会闪一下工作台。
          switchMainView("chat");
          if (cancelled) return;
          beginNavigationRestore();
          const opening = handleSelectSessionRef.current?.(
            {
              key: urlState.session,
              session_key: urlState.session,
              root_id: preferredRoot,
              _nodeId: urlNode || owner, _startupOpen: selection,
            },
            // 已经切到 chat 了，别让 handleSelectSession 再按 URL 的 view 改回去
            // （深链 ?session=k&view=board 也一律进对话：会话 id 是明确的落点）。
            { preserveMainView: true, urlNode: urlNode, preserveTaskSelection: !!urlState.task },
          );
          endNavigationRestore();
          await opening;
        } else if (urlState.file) {
          await ensurePluginsLoaded(preferredRoot);
          if (cancelled) return;
          switchMainView("files");
          beginNavigationRestore();
          actionHandlersRef.current.open({
            path: urlState.file,
            root: preferredRoot,
            cursor: urlState.cursor,
            preservePluginQuery: true,
            preserveMainView: true,
          });
          endNavigationRestore();
        } else if (urlState.task || urlState.router) {
          switchMainView(urlState.view || "board");
        } else {
          if (cancelled) return;
          await showBoundSessionOrRootDir(preferredRoot, {
            pluginQuery: urlState.pluginQuery,
            loadSessionsOnRestore: true,
          });
        }
      } catch (err) {
        if (cancelled) {
          return;
        }
        reportError(
          "app.init_failed",
          String((err as Error)?.message || err || t("app.initFailed")),
        );
      } finally {
        settled = true;
      }
    })();
    return () => {
      cancelled = true;
      if (!settled) {
        didInitRef.current = false;
      }
    };
  }, [
    ensurePluginsLoaded,
    loadManagedRootPayloads,
    loadMultiProjectSessionGroups,
    loadSessionsForRoot,
    refreshTreeDir,
    showBoundSessionOrRootDir,
    bootstrapState.phase,
  ])
}
