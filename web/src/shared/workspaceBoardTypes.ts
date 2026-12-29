import type { SessionItem } from "../components/session/sessionListTypes";
import type { TaskOverviewItem } from "./taskTypes";

/** Cross-node task overview item marked with the node that supplied it. */
export type WorkspaceTaskItem = TaskOverviewItem & { nodeId: string };

/** One project group displayed by the cross-project workspace board. */
export type WorkspaceProjectGroup = {
  key: string;
  rootId: string;
  rootName: string;
  nodeId: string;
  color: string | null;
  tasks: WorkspaceTaskItem[];
};

export type WorkspaceProjectTarget = Pick<WorkspaceProjectGroup, "rootId" | "rootName" | "nodeId">;

export type WorkspaceBoard = {
  projects: WorkspaceProjectGroup[];
  loading: boolean;
  unreachableNodes: Array<{ id: string; name: string }>;
  refresh: () => void;
};

export type WorkspaceRecentVisit = {
  rootId: string;
  nodeId: string;
  sessionKey: string;
  visitedAt: string;
};

export type WorkspaceRecentSession = WorkspaceRecentVisit & {
  projectName: string;
  sessionTitle: string;
  session: SessionItem;
  taskId: string;
};

export type WorkspaceSessionSummary = {
  rootId: string;
  nodeId: string;
  projectName: string;
  sessionKey: string;
  sessionTitle: string;
  session: SessionItem;
  state: "running" | "awaiting";
};

export const WORKSPACE_RECENT_VISITS_STORAGE_KEY = "mindfs-workspace-recent-visits";

export function normalizeWorkspaceRecentVisits(value: unknown): WorkspaceRecentVisit[] {
  if (!Array.isArray(value)) return [];
  const candidates: WorkspaceRecentVisit[] = [];
  const seen = new Set<string>();
  for (const item of value) {
    if (!item || typeof item !== "object") continue;
    const visit = item as Record<string, unknown>;
    const rootId = String(visit.rootId || "").trim();
    const nodeId = String(visit.nodeId || "").trim();
    const sessionKey = String(visit.sessionKey || "").trim();
    const visitedAt = String(visit.visitedAt || "").trim();
    if (!rootId || !nodeId || !sessionKey || !visitedAt) continue;
    candidates.push({ rootId, nodeId, sessionKey, visitedAt });
  }
  const visits: WorkspaceRecentVisit[] = [];
  for (const visit of candidates.sort((a, b) => b.visitedAt.localeCompare(a.visitedAt))) {
    const key = workspaceVisitKey(visit);
    if (seen.has(key)) continue;
    seen.add(key);
    visits.push(visit);
    if (visits.length >= 12) break;
  }
  return visits;
}

export function workspaceVisitKey(visit: Pick<WorkspaceRecentVisit, "rootId" | "nodeId" | "sessionKey">): string {
  return `${visit.nodeId}::${visit.rootId}::${visit.sessionKey}`;
}

export function recordWorkspaceVisit(
  visits: WorkspaceRecentVisit[],
  next: WorkspaceRecentVisit,
  limit = 8,
): WorkspaceRecentVisit[] {
  const clean = {
    rootId: String(next.rootId || "").trim(),
    nodeId: String(next.nodeId || "").trim(),
    sessionKey: String(next.sessionKey || "").trim(),
    visitedAt: String(next.visitedAt || "").trim(),
  };
  if (!clean.rootId || !clean.nodeId || !clean.sessionKey || !clean.visitedAt) return visits;
  const key = workspaceVisitKey(clean);
  return [clean, ...visits.filter((visit) => workspaceVisitKey(visit) !== key)]
    .sort((a, b) => b.visitedAt.localeCompare(a.visitedAt))
    .slice(0, Math.max(1, limit));
}

export const WORKSPACE_FILTERS = ["all", "active", "blocked"] as const;
export type WorkspaceBoardFilter = (typeof WORKSPACE_FILTERS)[number];
