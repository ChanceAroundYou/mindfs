import { beginNavigationRestore, endNavigationRestore, updateNavigationIndex } from "../services/platform/backNavigation";
import type { Dispatch, SetStateAction, RefObject, useEffect } from "react";
import type { FilePayload } from "../services/file";
import type { MainViewMode, URLState, readURLState } from "./appPath";
import type { SessionItem } from "./appSession";
import type { ActionHandlers } from "./useActionHandlers";

export interface usePopStateSyncParams {
  actionHandlers: ActionHandlers;
  currentRootIdRef: RefObject<string | null>;
  fileCursorRef: RefObject<number>;
  fileRef: RefObject<FilePayload | null>;
  handleSelectSessionRef: RefObject<((session: any, options?: { preserveTaskSelection?: boolean; preserveMainView?: boolean; urlNode?: string | null; }) => Promise<void>) | null>;
  lastNonChatViewRef: RefObject<MainViewMode>;
  loadSessionsForRoot: (rootID: string, options?: { beforeTime?: string | undefined; afterTime?: string | undefined; replace?: boolean | undefined; force?: boolean | undefined; } | undefined) => Promise<void>;
  mainViewRef: RefObject<MainViewMode>;
  readURLState: typeof readURLState;
  refreshTreeDir: (rootID: string, dirPath: string, syncMain: boolean) => Promise<void>;
  replaceURLState: (next: URLState) => void;
  selectRootNode: (rootId: string, nodeId?: string | undefined) => void;
  selectedSessionRef: RefObject<SessionItem | null>;
  setCurrentRootId: Dispatch<SetStateAction<string | null>>;
  setMainView: Dispatch<SetStateAction<MainViewMode>>;
  setPluginQuery: Dispatch<SetStateAction<Record<string, string>>>;
  showBoundSessionOrRootDir: (rootID: string, options?: { pluginQuery?: Record<string, string> | undefined; closeLeftSidebar?: boolean | undefined; loadSessionsOnRestore?: boolean | undefined; suppressTreeExpand?: boolean | undefined; } | undefined) => Promise<void>;
  switchMainView: (mode: MainViewMode) => void;
  useEffect: typeof useEffect;
}

export function usePopStateSync(params: usePopStateSyncParams) {
  const actionHandlers = params.actionHandlers;
  const currentRootIdRef = params.currentRootIdRef;
  const fileCursorRef = params.fileCursorRef;
  const fileRef = params.fileRef;
  const handleSelectSessionRef = params.handleSelectSessionRef;
  const lastNonChatViewRef = params.lastNonChatViewRef;
  const loadSessionsForRoot = params.loadSessionsForRoot;
  const mainViewRef = params.mainViewRef;
  const readURLState = params.readURLState;
  const refreshTreeDir = params.refreshTreeDir;
  const replaceURLState = params.replaceURLState;
  const selectRootNode = params.selectRootNode;
  const selectedSessionRef = params.selectedSessionRef;
  const setCurrentRootId = params.setCurrentRootId;
  const setMainView = params.setMainView;
  const setPluginQuery = params.setPluginQuery;
  const showBoundSessionOrRootDir = params.showBoundSessionOrRootDir;
  const switchMainView = params.switchMainView;
  const useEffect = params.useEffect;

  useEffect(() => {
      async function handlePopState() {
        const state = readURLState();
        window.dispatchEvent(new CustomEvent("mindfs:navigation-restore", { detail: state }));
        if (state.root) {
          setCurrentRootId(state.root);
          selectRootNode(state.root, state.node || undefined);
        }
        setPluginQuery(state.pluginQuery);
        switchMainView(state.view || (state.session ? "chat" : state.file ? "files" : "workspace"));
        if (!state.root) {
          return;
        }
        if (state.session) {
          const currentSessionKey =
            selectedSessionRef.current?.key ||
            selectedSessionRef.current?.session_key ||
            "";
          const currentSessionRoot =
            (selectedSessionRef.current?.root_id as string | undefined) ||
            currentRootIdRef.current ||
            "";
          if (
            state.session !== currentSessionKey ||
            state.root !== currentSessionRoot ||
            (state.node || "") !== String((selectedSessionRef.current as any)?._nodeId || "")
          ) {
            await handleSelectSessionRef.current?.(
              {
                key: state.session,
                session_key: state.session,
                root_id: state.root,
                _nodeId: state.node,
              },
              { preserveMainView: !!state.view && state.view !== "chat", urlNode: state.node, preserveTaskSelection: !!state.task },
            );
          }
          return;
        }
        if (state.file) {
          const currentPath = fileRef.current?.path || "";
          const currentRoot = currentRootIdRef.current || "";
          const currentCursor = fileCursorRef.current;
          if (
            !!state.node || state.file !== currentPath ||
            state.root !== currentRoot ||
            state.cursor !== currentCursor
          ) {
            await actionHandlers.open({
              path: state.file,
              root: state.root,
              nodeId: state.node,
              cursor: state.cursor,
              preservePluginQuery: true,
              preserveMainView: !!state.view && state.view !== "files",
            });
          }
          return;
        }
        if (state.view === "board" || state.view === "workspace") return;
        if (state.view === "files") {
          await actionHandlers.open_dir({ path: state.root, root: state.root, nodeId: state.node, isRoot: true, forceDirectory: true, preservePluginQuery: true });
          return;
        }
        await showBoundSessionOrRootDir(state.root, {
            pluginQuery: state.pluginQuery,
            loadSessionsOnRestore: true,
          });
      }
  
      const onPopState = (event: PopStateEvent) => {
        if (!updateNavigationIndex(event)) return;
        beginNavigationRestore();
        try { void handlePopState(); } finally { endNavigationRestore(); }
      };
      window.addEventListener("popstate", onPopState);
      return () => window.removeEventListener("popstate", onPopState);
    }, [actionHandlers, loadSessionsForRoot, refreshTreeDir, showBoundSessionOrRootDir])
}
