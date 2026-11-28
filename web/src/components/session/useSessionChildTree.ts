import { useEffect, useRef, useState } from "react";
import { pruneChildState } from "../../shared/sessionTree";
import { parseForkSessionSource } from "./sessionListShared";
import { orderTaskGroupedRows, rememberTaskSessions, taskGroupShowsMembers, taskSessionSeenCount } from "./sessionTaskGroups";
import type { SessionItem, VisibleSessionRow } from "./sessionListTypes";

type Scope = { rootId?: string; nodeId?: string };
type LoadChildren = (parent: SessionItem, options?: { beforeTime?: string }) => Promise<{ hasMore?: boolean } | void> | { hasMore?: boolean } | void;

/**
 * 这条子会话此刻算不算「在跑」。
 *
 * pending 是服务端真相表 + 本地事件给同一把灯；presence 是列表侧一次性算好的四态
 * （delegating 不算自己在跑，它的后代仍会独立命中）。两处判据任一为真即可 ——
 * 在跑的子会话必须可见，不能因为父会话没被选中、或折叠只取前 3 条而被埋掉。
 */
function isRunningSession(item: SessionItem): boolean {
  return (
    item.pending === true ||
    item.presence === "running" ||
    item.presence === "awaiting"
  );
}

/**
 * 折叠态要显示的 children：只留在跑的子会话，以及通往选中/在跑会话的那条链。
 *
 * 2026-11-28 用户决策：子会话默认全部收起，不再默认铺出前 3 条。但「在跑的子代理
 * 必须看得见」和「选中的会话不能从列表里消失」这两条仍然成立，所以折叠态按
 * activeParents（选中链路 + 在跑链路）过滤，而不是完全清空。
 */
function collapsedChildSessions(children: SessionItem[], activeParents: Set<string>): SessionItem[] {
  return children.filter((child) => activeParents.has(child.key));
}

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
  const [expandedChildren, setExpandedChildren] = useState<Record<string, boolean>>({});
  // 任务分组默认折叠（2026-11-20 用户决策：和子会话的展开一个逻辑）。
  // 用「显式展开集合」而不是「显式收起集合」：默认态就是没有键，列表重排、
  // 新任务出现都不会把用户的意图带偏。
  const [expandedTaskGroups, setExpandedTaskGroups] = useState<Record<string, boolean>>({});
  const [loadingChildren, setLoadingChildren] = useState<Record<string, boolean>>({});
  const [childrenHasMore, setChildrenHasMore] = useState<Record<string, boolean>>({});

  // 展开态不持久化，随选中会话切换复位（2026-11-28 用户决策：不点击就默认不打开，
  // 切到别的父级会话后下次也不会自动展开）。在渲染期调整状态而不是用 effect，
  // 避免切换那一帧还按旧展开态画出一屏子会话。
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
    const parentByKey = new Map<string, string>();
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
      parentByKey.set(item.key, parentKey);
    }
    const activeParents = new Set<string>();
    const scopeMatches = !selectedScope ||
      (selectedScope.rootId === scope.rootId && selectedScope.nodeId === scope.nodeId);
    if (selectedKey && scopeMatches) {
      activeParents.add(selectedKey);
      let parentKey = parentByKey.get(selectedKey) || "";
      while (parentKey) {
        activeParents.add(parentKey);
        parentKey = parentByKey.get(parentKey) || "";
      }
    }
    // 在跑的子会话连同它的祖先链一起可见 —— 侧栏不是在跑会话的唯一入口，
    // 父会话没被选中时也要能把活着的那条子代理露出来。
    for (const item of items) {
      if (!isRunningSession(item)) continue;
      activeParents.add(item.key);
      let parentKey = parentByKey.get(item.key) || "";
      while (parentKey && !activeParents.has(parentKey)) {
        activeParents.add(parentKey);
        parentKey = parentByKey.get(parentKey) || "";
      }
    }
    const rows: VisibleSessionRow[] = [];
    const append = (item: SessionItem, nested = false, stripNamePrefix?: string) => {
      const children = childrenByParent.get(item.key) || [];
      const key = stateKey(item, scope);
      const expanded = !!expandedChildren[key];
      const active = activeParents.has(item.key);
      // 默认全部收起，只留选中/在跑那条链；展开后才铺出全部子会话。
      const visible = active ? (expanded ? children : collapsedChildSessions(children, activeParents)) : [];
      // 收展按钮只挂在「被选中的父会话」卡上（2026-11-28 用户决策：
      // 父级会话未被选中时连按钮都隐藏），位置在卡片三点菜单左侧。
      const childToggle =
        children.length > 0 && !!selectedKey && scopeMatches && item.key === selectedKey
          ? { expanded, loading: !!loadingChildren[key] }
          : undefined;
      rows.push({ type: "session", session: item, nested, stripNamePrefix, childToggle });
      // 真正的子会话不带任务前缀：它们以自己的名字挂在父会话下面。
      visible.forEach((child) => append(child, nested));
      // 文本行只在展开后还有下一批时保留，负责「加载更多子会话」；
      // 收起/展开本身由卡片上的图标负责，不再用文本按钮。
      if (active && expanded && childrenHasMore[key]) {
        rows.push({ type: "child-toggle", parent: item, expanded });
      }
    };
    // 任务分组（2026-11-20 用户决策）：同一 task_id 下的顶层会话先出分组头，
    // 成员紧随其后并缩进一级，且剥掉与分组头重复的共享前缀。分组只在有多条
    // 会话时出现，单条会话的展示不变。
    // 折叠（同日第二次决策）：默认收起，点分组头展开；选中的会话在组内时
    // 强制展开 —— 否则「点进一条会话」会让它自己从列表里消失。
    const membersByTask = new Map<string, SessionItem[]>();
    for (const item of topLevel) {
      const taskId = String(item.task_id || "").trim();
      if (!taskId) continue;
      const members = membersByTask.get(taskId) || [];
      members.push(item);
      membersByTask.set(taskId, members);
    }
    const hiddenTaskIds = new Set<string>();
    // 分组判据里的「这个任务一共几条会话」要跨刷新活着：列表每次重建都只是一个
    // 窗口（多项目侧栏每根 6 条），成员滑出去分组就凭空消失。后端
    // task_session_count 缺席时用这份进程内记忆兜底，作用域按 节点::项目 分开。
    const tallyScope = `${String(scope.nodeId || (topLevel[0] as any)?._nodeId || "").trim()}\u0000${String(scope.rootId || topLevel[0]?.root_id || "").trim()}`;
    rememberTaskSessions(tallyScope, topLevel);
    for (const entry of orderTaskGroupedRows(topLevel, (taskId) => taskSessionSeenCount(tallyScope, taskId))) {
      if (entry.kind === "group") {
        const members = membersByTask.get(entry.taskId) || [];
        const expanded = taskGroupShowsMembers(expandedTaskGroups, entry.taskId, members, selectedKey);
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

  const toggleChild = async (row: Extract<VisibleSessionRow, { type: "child-toggle" }>, items: SessionItem[], scope: Scope = {}) => {
    const key = stateKey(row.parent, scope);
    if (!row.expanded) {
      setExpandedChildren((prev) => ({ ...prev, [key]: true }));
      await loadChildren(row.parent, scope);
      return;
    }
    if (childrenHasMore[key]) {
      const lastChild = items.filter((item) => item.parent_session_key === row.parent.key)
        .sort((left, right) => (Date.parse(left.updated_at || "") || 0) - (Date.parse(right.updated_at || "") || 0))[0];
      await loadChildren(row.parent, scope, lastChild?.updated_at);
      return;
    }
    setExpandedChildren((prev) => ({ ...prev, [key]: false }));
  };

  const collapseChild = (parent: SessionItem, scope: Scope = {}) => {
    const key = stateKey(parent, scope);
    setExpandedChildren((prev) => ({ ...prev, [key]: false }));
  };

  return { buildRows, toggleChild, collapseChild, toggleTaskGroup, expandedChildren, expandedTaskGroups, loadingChildren, childrenHasMore, stateKey, setExpandedChildren };
}
