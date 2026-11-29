import { useEffect, useRef, useState } from "react";
import { pruneChildState } from "../../shared/sessionTree";
import {
  childTreeMode,
  nextChildMode,
  visibleChildSessions,
  type ChildExpansionMap,
  type ChildTreeToggleState,
} from "./sessionChildTreeMode";
import { parseForkSessionSource } from "./sessionListShared";
import { orderTaskGroupedRows, rememberTaskSessions, taskSessionSeenCount } from "./sessionTaskGroups";
import type { SessionItem, VisibleSessionRow } from "./sessionListTypes";

type Scope = { rootId?: string; nodeId?: string };
type LoadChildren = (parent: SessionItem, options?: { beforeTime?: string }) => Promise<{ hasMore?: boolean } | void> | { hasMore?: boolean } | void;

export function useSessionChildTree({
  sessions,
  selectedKey,
  selectedScope,
  stateKey,
  liveKeys,
  onLoadChildren,
}: {
  sessions: SessionItem[];
  selectedKey: string;
  selectedScope?: Scope;
  stateKey: (session: SessionItem, scope: Scope) => string;
  liveKeys?: () => Set<string>;
  onLoadChildren?: LoadChildren;
}) {
  // G-SP：只有这一份三态表。0 全收（默认）、1 最新 3 个、2 全展开。
  // 选中链、运行链、任务组成员身份都不再参与可见性推导。
  const [expandedChildren, setExpandedChildren] = useState<ChildExpansionMap>({});
  const [expandedTaskGroups, setExpandedTaskGroups] = useState<Record<string, boolean>>({});
  const [loadingChildren, setLoadingChildren] = useState<Record<string, boolean>>({});
  const [childrenHasMore, setChildrenHasMore] = useState<Record<string, boolean>>({});

  // 不持久化，随选中会话切换整表复位。渲染期调整状态，避免切换那一帧
  // 还按旧档位画出一屏子会话。
  const selectionId = `${selectedScope?.nodeId || ""}\u0000${selectedScope?.rootId || ""}\u0000${selectedKey}`;
  const selectionRef = useRef(selectionId);
  if (selectionRef.current !== selectionId) {
    selectionRef.current = selectionId;
    if (Object.keys(expandedChildren).length) setExpandedChildren({});
  }

  useEffect(() => {
    const live = liveKeys?.() || new Set(sessions.map((item) => item.key).filter(Boolean));
    setExpandedChildren((prev) => pruneChildState(prev, live));
    setLoadingChildren((prev) => pruneChildState(prev, live));
    setChildrenHasMore((prev) => pruneChildState(prev, live));
  }, [sessions, stateKey, liveKeys]);

  const buildRows = (items: SessionItem[], scope: Scope = {}): VisibleSessionRow[] => {
    if (!items.length) return [];
    const childrenByParent = new Map<string, SessionItem[]>();
    const keys = new Set(items.map((item) => item.key));
    const topLevel: SessionItem[] = [];
    for (const item of items) {
      if (parseForkSessionSource(item.source)) {
        topLevel.push(item);
        continue;
      }
      const parentKey = String(item.parent_session_key || "").trim();
      if (!parentKey || !keys.has(parentKey)) {
        topLevel.push(item);
        continue;
      }
      const children = childrenByParent.get(parentKey) || [];
      children.push(item);
      childrenByParent.set(parentKey, children);
    }
    const scopeMatches = !selectedScope ||
      (selectedScope.rootId === scope.rootId && selectedScope.nodeId === scope.nodeId);
    const rows: VisibleSessionRow[] = [];
    const append = (item: SessionItem, nested = false, stripNamePrefix?: string) => {
      const children = childrenByParent.get(item.key) || [];
      const key = stateKey(item, scope);
      const mode = childTreeMode(expandedChildren, key);
      const visible = visibleChildSessions(children, mode);
      // 按钮仍只挂在被选中的父会话卡上，位置在灯/时间左侧。
      const childToggle =
        !!selectedKey && scopeMatches && item.key === selectedKey && children.length > 0
          ? {
              mode,
              loading: !!loadingChildren[key],
              childCount: children.length,
              hasMore: !!childrenHasMore[key],
            }
          : undefined;
      rows.push({ type: "session", session: item, nested, stripNamePrefix, childToggle });
      visible.forEach((child) => append(child, nested));
      // 只有「全展开」档才可能有下一批；这一行只做分页，不参与收展。
      if (mode === 2 && childrenHasMore[key]) {
        rows.push({ type: "child-toggle", parent: item });
      }
    };
    const membersByTask = new Map<string, SessionItem[]>();
    for (const item of topLevel) {
      const taskId = String(item.task_id || "").trim();
      if (!taskId) continue;
      const members = membersByTask.get(taskId) || [];
      members.push(item);
      membersByTask.set(taskId, members);
    }
    const hiddenTaskIds = new Set<string>();
    const tallyScope = `${String(scope.nodeId || (topLevel[0] as any)?._nodeId || "").trim()}\u0000${String(scope.rootId || topLevel[0]?.root_id || "").trim()}`;
    rememberTaskSessions(tallyScope, topLevel);
    for (const entry of orderTaskGroupedRows(topLevel, (taskId) => taskSessionSeenCount(tallyScope, taskId))) {
      if (entry.kind === "group") {
        const members = membersByTask.get(entry.taskId) || [];
        const expanded = !!expandedTaskGroups[entry.taskId];
        if (!expanded) hiddenTaskIds.add(entry.taskId);
        rows.push({ type: "task-group", taskId: entry.taskId, label: entry.label, number: entry.number, expanded, members });
        continue;
      }
      if (entry.taskId && hiddenTaskIds.has(entry.taskId)) continue;
      append(entry.session, entry.nested, entry.groupLabel);
    }
    return rows;
  };

  const toggleTaskGroup = (taskId: string) => {
    setExpandedTaskGroups((prev) => ({ ...prev, [taskId]: !prev[taskId] }));
  };

  const loadChildren = async (parent: SessionItem, scope: Scope = {}, beforeTime?: string) => {
    const key = stateKey(parent, scope);
    if (!onLoadChildren || loadingChildren[key]) return;
    setLoadingChildren((prev) => ({ ...prev, [key]: true }));
    try {
      const result = await onLoadChildren(parent, beforeTime ? { beforeTime } : undefined);
      setChildrenHasMore((prev) => ({ ...prev, [key]: !!result?.hasMore }));
    } finally {
      setLoadingChildren((prev) => ({ ...prev, [key]: false }));
    }
  };

  // 同一个按钮按 全收 → 最新 3 个 → 全展开 → 全收 循环。
  // 已加载子会话不超过 3 条且没有下一页时，第一档就是全展开，下一次点击直接收回，
  // 不再经过一个内容完全相同的「全展开」档。
  const cycleChild = async (
    parent: SessionItem,
    toggle: ChildTreeToggleState,
    scope: Scope = {},
  ) => {
    const key = stateKey(parent, scope);
    const next = nextChildMode(toggle.mode, toggle.childCount, toggle.hasMore);
    setExpandedChildren((prev) => ({ ...prev, [key]: next }));
    if (toggle.mode === 0 && next === 1) await loadChildren(parent, scope);
  };

  // 加载更多只翻页，不改档位；没有它，「全展开」只能看到服务端首批。
  const loadMoreChildren = async (row: Extract<VisibleSessionRow, { type: "child-toggle" }>, items: SessionItem[], scope: Scope = {}) => {
    const key = stateKey(row.parent, scope);
    if (!childrenHasMore[key]) return;
    const oldestChild = items
      .filter((item) => item.parent_session_key === row.parent.key)
      .sort((left, right) => (Date.parse(left.updated_at || "") || 0) - (Date.parse(right.updated_at || "") || 0))[0];
    await loadChildren(row.parent, scope, oldestChild?.updated_at);
  };

  return { buildRows, cycleChild, loadMoreChildren, toggleTaskGroup, expandedChildren, expandedTaskGroups, loadingChildren, childrenHasMore, stateKey, setExpandedChildren };
}
