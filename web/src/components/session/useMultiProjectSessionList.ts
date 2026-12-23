import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { type DirectorySortMode, sortDirectoryEntries } from "../../services/prefs/directorySort";
import { getNodes, PALETTE } from "../../services/net/nodeRegistry";
import { resolveGroupColor } from "../../shared/sessionGroupDisplay";
import { mergeSessionItems, orderProjectGroupsByNode } from "../../services/session/sessionListMerge";
import { scopeKey } from "../../shared/scope";
import {
  optimisticProjectPin,
  readPins,
  refreshPinsFromServer,
  setProjectPin,
  subscribePins,
  writePins,
} from "../../services/pins";

import type { ChildTreeToggleState } from "./sessionChildTreeMode";
import type {
  ProjectSessionGroup,
  SessionItem,
  VisibleSessionRow,
} from "./sessionListTypes";
import { useSessionChildTree } from "./useSessionChildTree";

type UseMultiProjectSessionListOptions = {
  groups: ProjectSessionGroup[];
  selectedKey: string;
  selectedRootId: string;
  selectedNodeId: string;
  projectSortMode: DirectorySortMode;
  onLoadChildren?: (
    session: SessionItem,
    options?: { beforeTime?: string },
  ) => Promise<{ hasMore?: boolean } | void> | { hasMore?: boolean } | void;
  // 归档视图：项目分组无条件默认折叠，既不读也不写主列表的持久化展开态；
  // resetKey 变化时（每次打开归档面板）把手动展开也清回全折叠。
  defaultProjectCollapsed?: boolean;
  projectExpansionResetKey?: string;
};

const EXPANDED_PROJECTS_STORAGE_KEY = "mindfs:sessionPanelExpandedProjects:v1";

function loadExpandedMap(key: string): Record<string, boolean> {
  if (typeof window === "undefined") return {};
  try {
    const raw = window.localStorage.getItem(key);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const out: Record<string, boolean> = {};
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (k && typeof v === "boolean") out[k] = v;
    }
    return out;
  } catch {
    return {};
  }
}

function persistExpandedMap(key: string, value: Record<string, boolean>): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(key, JSON.stringify(value || {}));
  } catch {}
}
export function useMultiProjectSessionList({
  groups,
  selectedKey,
  selectedRootId,
  selectedNodeId,
  projectSortMode,
  onLoadChildren,
  defaultProjectCollapsed = false,
  projectExpansionResetKey,
}: UseMultiProjectSessionListOptions) {
  const [expandedProjects, setExpandedProjects] = useState<Record<string, boolean>>(
    () => (defaultProjectCollapsed ? {} : loadExpandedMap(EXPANDED_PROJECTS_STORAGE_KEY)),
  );

  useEffect(() => {
    if (defaultProjectCollapsed) return;
    persistExpandedMap(EXPANDED_PROJECTS_STORAGE_KEY, expandedProjects);
  }, [expandedProjects, defaultProjectCollapsed]);

  useEffect(() => {
    if (!defaultProjectCollapsed) return;
    setExpandedProjects({});
  }, [defaultProjectCollapsed, projectExpansionResetKey]);


  useEffect(() => {
    void refreshPinsFromServer().catch(() => {
      /* 拉不到就保留 store 里那份，不闪成全不置顶 */
    });
  }, [selectedRootId, selectedNodeId]);

  const pinsSnapshot = useSyncExternalStore(subscribePins, readPins, readPins);
  const pinnedProjects = pinsSnapshot.projects;
  const nodes = getNodes();

  const groupScopeKey = (group: ProjectSessionGroup) =>
    scopeKey(String((group as any)?._nodeId || "").trim(), group.rootId);

  const orderedGroups = useMemo(() => {
    const orderByName = new Map(nodes.map((n, i) => [String(n.name), i] as const));
    const nodeKey = (group: ProjectSessionGroup): string => {
      const nid = String((group as any)?._nodeId || "").trim();
      if (nid && nodes.some((node) => String(node.id || "").trim() === nid)) return nid;
      const nname = String((group as any)?._nodeName || "").trim();
      if (nname && orderByName.has(nname)) {
        return String(nodes[orderByName.get(nname)!]?.id || "").trim() || `unknown-name:${nname}`;
      }
      return nid ? `unknown-id:${nid}` : nname ? `unknown-name:${nname}` : "";
    };
    const compareByProjectSort = (a: ProjectSessionGroup, b: ProjectSessionGroup): number => {
      const ea = { name: a.rootName || a.rootId, path: a.rootId, is_dir: true } as Parameters<typeof sortDirectoryEntries>[0][number];
      const eb = { name: b.rootName || b.rootId, path: b.rootId, is_dir: true } as Parameters<typeof sortDirectoryEntries>[0][number];
      const sorted = sortDirectoryEntries([ea, eb], projectSortMode);
      if (sorted[0] === ea && sorted[1] === eb) return -1;
      if (sorted[0] === eb && sorted[1] === ea) return 1;
      return 0;
    };
    return orderProjectGroupsByNode(
      groups,
      nodes.map((node) => String(node.id || "").trim()).filter(Boolean),
      nodeKey,
      (group) => (pinnedProjects[groupScopeKey(group)] || 0) > 0,
      compareByProjectSort,
    );
  }, [groups, nodes, pinnedProjects, projectSortMode]);

  const togglePinnedProject = (group: ProjectSessionGroup) => {
    const key = groupScopeKey(group);
    const pinned = !readPins().projects[key];
    const rollback = optimisticProjectPin(key, pinned);
    void setProjectPin(key, pinned).then(
      (next) => {
        writePins(next);
      },
      () => {
        rollback();
      },
    );
  };

  const sessionByKey = useMemo(() => {
    const byKey = new Map<string, SessionItem>();
    for (const group of groups) {
      for (const item of group.sessions) {
        const sessionRoot = item.root_id || group.rootId;
        const itemNodeId = String((item as any)?._nodeId || (group as any)?._nodeId || "").trim();
        byKey.set(`${sessionRoot}:${item.key}`, item);
        byKey.set(scopeKey(itemNodeId, sessionRoot ? `${sessionRoot}:${item.key}` : item.key), item);
        byKey.set(item.key, item);
      }
    }
    return byKey;
  }, [groups]);

  const childStateKey = (session: SessionItem, fallbackRootId = "", fallbackNodeId = "") => {
    const rootId = session.root_id || fallbackRootId;
    const nodeId = String((session as any)?._nodeId || fallbackNodeId || "").trim();
    return `${scopeKey(nodeId, rootId)}:${session.key}`;
  };
  const childTree = useSessionChildTree({
    sessions: groups.find((group) => groupScopeKey(group) === scopeKey(selectedNodeId, selectedRootId))?.sessions || [],
    selectedKey,
    selectedScope: { rootId: selectedRootId, nodeId: selectedNodeId },
    stateKey: (session, scope) => childStateKey(session, scope.rootId, scope.nodeId),
    onLoadChildren,
  });
  const { loadingChildren, childrenHasMore } = childTree;
  const buildRows = (items: SessionItem[], rootId: string, nodeId = "") =>
    childTree.buildRows(items, { rootId, nodeId });
  const toggleTaskGroup = (taskId: string) => childTree.toggleTaskGroup(taskId);
  const loadMoreChildren = (
    row: Extract<VisibleSessionRow, { type: "child-toggle" }>,
    items: SessionItem[],
    rootId: string,
    nodeId = "",
  ) => childTree.loadMoreChildren(row, items, { rootId, nodeId });
  const cycleChild = (parent: SessionItem, toggle: ChildTreeToggleState, rootId: string, nodeId = "") =>
    childTree.cycleChild(parent, toggle, { rootId, nodeId });

  const selectedProject = scopeKey(selectedNodeId, selectedRootId);
  useEffect(() => {
    if (!defaultProjectCollapsed && selectedKey && selectedRootId) {
      setExpandedProjects((prev) => prev[selectedProject] ? prev : { ...prev, [selectedProject]: true });
    }
  }, [defaultProjectCollapsed, selectedKey, selectedProject, selectedRootId]);

  const groupDefaultExpanded = (group: ProjectSessionGroup) =>
    !defaultProjectCollapsed && group === orderedGroups[0];
  const isProjectExpanded = (group: ProjectSessionGroup) =>
    expandedProjects[groupScopeKey(group)] ?? groupDefaultExpanded(group);

  const handleProjectHeaderToggle = (group: ProjectSessionGroup) => {
    const key = groupScopeKey(group);
    setExpandedProjects((prev) => {
      const next = { ...prev };
      for (const candidate of orderedGroups) {
        const candidateKey = groupScopeKey(candidate);
        if (next[candidateKey] === undefined && groupDefaultExpanded(candidate)) {
          next[candidateKey] = true;
        }
      }
      const expanded = prev[key] ?? groupDefaultExpanded(group);
      next[key] = !expanded;
      return next;
    });
  };

  return {
    nodes,
    pinsSnapshot,
    pinnedProjects,
    orderedGroups,
    sessionByKey,
    togglePinnedProject,
    handleProjectHeaderToggle,
    isProjectExpanded,
    groupScopeKey,
    buildRows,
    toggleTaskGroup,
    loadMoreChildren,
    cycleChild,
    loadingChildren,
    childrenHasMore,
    childStateKey,
  };
}
