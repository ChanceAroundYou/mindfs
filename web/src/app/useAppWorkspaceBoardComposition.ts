import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getActiveNode } from "../services/net/nodeRegistry";
import type { KanbanTask, TaskDetail } from "../services/tasks";
import { loadWorkspaceCollapsed, loadWorkspaceFilter, saveWorkspaceCollapsed, saveWorkspaceFilter } from "./appStorage";
import { accountScopedKey } from "./appStorage";
import type { WorkspaceBoardFilter } from "./appStorage";
import { useWorkspaceBoard } from "./useWorkspaceBoard";
import { workspaceLiveTask } from "../services/task/indexProjection";
import type { UseAppViewCompositionParams } from "./useAppViewCompositionTypes";
import type { MultiProjectSessionGroup, SessionItem } from "./appSession";
import {
  normalizeWorkspaceRecentVisits,
  recordWorkspaceVisit as recordVisit,
  WORKSPACE_RECENT_VISITS_STORAGE_KEY,
  type WorkspaceRecentSession,
  type WorkspaceRecentVisit,
  type WorkspaceProjectTarget,
  type WorkspaceSessionSummary,
  workspaceVisitKey,
} from "../shared/workspaceBoardTypes";

const RECENT_VISITS_LIMIT = 8;

export function resolveWorkspaceRecentSessions(
  visits: WorkspaceRecentVisit[],
  groups: MultiProjectSessionGroup[],
  getProjectLabel?: (rootId: string, nodeId: string) => string,
): WorkspaceRecentSession[] {
  const available = new Map<string, { projectName: string; session: SessionItem }>();
  for (const group of groups) {
    for (const session of group.sessions || []) {
      const sessionKey = String(session.key || session.session_key || "").trim();
      const nodeId = String(group._nodeId || session._nodeId || "").trim();
      if (!sessionKey || !nodeId) continue;
      available.set(workspaceVisitKey({ rootId: group.rootId, nodeId, sessionKey }), {
        projectName: getProjectLabel?.(group.rootId, nodeId) || group.rootName || group.rootId,
        session,
      });
    }
  }
  return visits.flatMap((visit) => {
    const item = available.get(workspaceVisitKey(visit));
    return item ? [{
      ...visit,
      session: item.session,
      projectName: item.projectName,
      sessionTitle: String(item.session.title || item.session.name || item.session.key || item.session.session_key),
      taskId: String(item.session.task_id || ""),
    }] : [];
  });
}

export function resolveWorkspaceSessionSummaries(groups: MultiProjectSessionGroup[], getProjectLabel?: (rootId: string, nodeId: string) => string): WorkspaceSessionSummary[] {
  const result: WorkspaceSessionSummary[] = [];
  for (const group of groups) {
    const nodeId = String(group._nodeId || "").trim();
    if (!nodeId) continue;
    for (const session of group.sessions || []) {
      if (session.task_id || session.parent_session_key) continue;
      const sessionKey = String(session.key || session.session_key || "").trim();
      if (!sessionKey) continue;
      const awaiting = session.awaiting_answer === true || session.presence === "awaiting";
      const running = session.pending === true || session.presence === "running" || session.presence === "delegating";
      const state = awaiting ? "awaiting" : running ? "running" : null;
      if (!state) continue;
      result.push({
        rootId: group.rootId,
        nodeId,
        projectName: getProjectLabel?.(group.rootId, nodeId) || group.rootName || group.rootId,
        sessionKey,
        session,
        sessionTitle: String(session.title || session.name || session.key || session.session_key),
        state,
      });
    }
  }
  return result;
}

function loadRecentVisits(storageKey: string): WorkspaceRecentVisit[] {
  try {
    const raw = window.localStorage.getItem(storageKey);
    return raw ? normalizeWorkspaceRecentVisits(JSON.parse(raw)) : [];
  } catch {
    return [];
  }
}

export function useAppWorkspaceBoardComposition({
  workspaceOpen, workspaceBoardRefreshRef, managedRootIds, getRootDisplayName,
  getDisplayNodeColor, getProjectLabel, getNodeIdForRoot, currentRootIdRef, taskDetailsById,
  groupsWithPresence, selectedSession, currentRootNodeId,
}: Pick<UseAppViewCompositionParams,
  "workspaceOpen" | "workspaceBoardRefreshRef" | "managedRootIds" | "getRootDisplayName" |
  "getDisplayNodeColor" | "getProjectLabel" | "getNodeIdForRoot" | "currentRootIdRef" | "taskDetailsById" |
  "selectedSession" | "currentRootNodeId"
> & { groupsWithPresence: MultiProjectSessionGroup[] }) {
  // 跨项目工作台：按项目聚合的跨节点任务总览（扇出与建组都在 useWorkspaceBoard 内）。
  // refreshToken 由刷新按钮驱动；WS 的高频推送靠 C1 放行的 task.updated 增量更新就地生效，
  // 不驱动整包重拉（否则多节点扇出会被事件风暴打爆）。
  const [workspaceBoardToken, setWorkspaceBoardToken] = useState(0);
  const [workspaceFilter, setWorkspaceFilter] = useState<WorkspaceBoardFilter>(loadWorkspaceFilter);
  const [workspaceCollapsedKeys, setWorkspaceCollapsedKeys] = useState<Set<string>>(loadWorkspaceCollapsed);
  const recentStorageKey = accountScopedKey(WORKSPACE_RECENT_VISITS_STORAGE_KEY);
  const [recentVisits, setRecentVisits] = useState<WorkspaceRecentVisit[]>(() => loadRecentVisits(recentStorageKey));
  const recentVisitsRef = useRef(recentVisits);
  const lastSelectedVisitRef = useRef("");
  useEffect(() => {
    const next = loadRecentVisits(recentStorageKey);
    recentVisitsRef.current = next;
    setRecentVisits(next);
    lastSelectedVisitRef.current = "";
  }, [recentStorageKey]);
  const recordWorkspaceVisit = useCallback((rootId: string, nodeId: string, sessionKey: string) => {
    const next = recordVisit(recentVisitsRef.current, {
      rootId, nodeId, sessionKey, visitedAt: new Date().toISOString(),
    }, RECENT_VISITS_LIMIT);
    recentVisitsRef.current = next;
    setRecentVisits(next);
    try { window.localStorage.setItem(recentStorageKey, JSON.stringify(next)); } catch {}
  }, [recentStorageKey]);
  const recentSessions = useMemo(
    () => resolveWorkspaceRecentSessions(recentVisits, groupsWithPresence, getProjectLabel),
    [recentVisits, groupsWithPresence, getProjectLabel],
  );
  const activeSessions = useMemo(() => resolveWorkspaceSessionSummaries(groupsWithPresence, getProjectLabel), [groupsWithPresence, getProjectLabel]);
  useEffect(() => {
    const sessionKey = String(selectedSession?.key || selectedSession?.session_key || "").trim();
    if (!sessionKey) return;
    const explicitRoot = String(selectedSession?.root_id || "").trim();
    const explicitNode = String(selectedSession?._nodeId || currentRootNodeId || "").trim();
    const matchingGroup = groupsWithPresence.find((group) =>
      (!explicitRoot || group.rootId === explicitRoot) && (!explicitNode || group._nodeId === explicitNode) && (group.sessions || []).some((session) =>
        String(session.key || session.session_key || "").trim() === sessionKey),
    );
    const rootId = explicitRoot || matchingGroup?.rootId || "";
    const nodeId = String(explicitNode || matchingGroup?._nodeId || getNodeIdForRoot(rootId) || "").trim();
    if (!rootId || !nodeId) return;
    const visitKey = workspaceVisitKey({ rootId, nodeId, sessionKey });
    if (lastSelectedVisitRef.current === visitKey) return;
    lastSelectedVisitRef.current = visitKey;
    recordWorkspaceVisit(rootId, nodeId, sessionKey);
  }, [selectedSession, groupsWithPresence, currentRootNodeId, getNodeIdForRoot, recordWorkspaceVisit]);
  const toggleWorkspaceProject = useCallback((key: string) => {
    setWorkspaceCollapsedKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      saveWorkspaceCollapsed(next);
      return next;
    });
  }, []);
  const changeWorkspaceFilter = useCallback((filter: WorkspaceBoardFilter) => {
    setWorkspaceFilter(filter);
    saveWorkspaceFilter(filter);
  }, []);
  // 卡片的新鲜度取自 taskDetailsById（applyTaskDetails 的唯一落点）。
  // 这里刻意由 state 派生而**不是**每次现读 ref：工作台那两个 useMemo 靠依赖变化
  // 才重算，走 ref 的话 React 看不见任何变化 —— 整条新鲜度路径会静默失效
  // （卡片照样纹丝不动，且没有任何报错可查）。useMemo 保住引用稳定，
  // 又让它在 taskDetailsById 真变时换新身份。
  const liveTasksById = useMemo(() => {
    const out: Record<string, KanbanTask> = {};
    for (const detail of Object.values(taskDetailsById)) {
      // A snapshot index may predate the workspace overview. A WS task update
      // is live and can safely update the row without pretending to contain events.
      const task = workspaceLiveTask(detail);
      if (task?.id) out[task.id] = task;
    }
    return out;
  }, [taskDetailsById]);
  const getLiveTask = useCallback((taskId: string) => liveTasksById[taskId], [liveTasksById]);
  const workspaceBoard = useWorkspaceBoard({
    enabled: workspaceOpen,
    refreshToken: workspaceBoardToken,
    managedRootIds,
    getRootDisplayName,
    getProjectLabel,
    getNodeColor: getDisplayNodeColor,
    getLiveTask,
    getNodeId: getNodeIdForRoot,
    fallbackNodeId: getNodeIdForRoot(String(currentRootIdRef.current || "")) || String(getActiveNode()?.id || ""),
    filter: workspaceFilter,
  });
  const quickLaunchProjects = useMemo<WorkspaceProjectTarget[]>(() => managedRootIds.flatMap((rootId) => {
    const nodeId = String(getNodeIdForRoot(rootId) || getActiveNode()?.id || "").trim();
    return nodeId ? [{ rootId, nodeId, rootName: getProjectLabel(rootId, nodeId) || getRootDisplayName(rootId, nodeId) || rootId }] : [];
  }), [managedRootIds, getNodeIdForRoot, getProjectLabel, getRootDisplayName]);
  // 渲染时挂上去，早期调用点（卡片动作、WS 处理器）转发到它。见 workspaceBoardRefreshRef。
  workspaceBoardRefreshRef.current = workspaceBoard.refresh;
  return {
    workspaceBoard, workspaceFilter, changeWorkspaceFilter, workspaceCollapsedKeys,
    recentSessions, activeSessions, recordWorkspaceVisit, quickLaunchProjects,
    toggleWorkspaceProject, setWorkspaceBoardToken,
  };
}
