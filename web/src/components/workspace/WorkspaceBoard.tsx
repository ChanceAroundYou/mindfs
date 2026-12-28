import React from "react";
import { useI18n } from "../../i18n";
import { useRefreshSpin } from "../../hooks";
import { useResponsive } from "../../app/appMisc";
import { isTaskRequiringAttention } from "../../app/appTask";
import { FloatingScroll } from "../common/FloatingScroll";
import { SyncIcon } from "../task/taskIcons";
import type { WorkspaceBoard as WorkspaceBoardData, WorkspaceBoardFilter, WorkspaceProjectTarget, WorkspaceRecentSession, WorkspaceSessionSummary, WorkspaceTaskItem } from "../../shared/workspaceBoardTypes";
import { WorkspaceProjectRow } from "./WorkspaceProjectRow";
import { WorkspaceQuickLaunch } from "./WorkspaceQuickLaunch";
import { WorkspaceTaskRow, type WorkspaceCardBindings } from "./WorkspaceTaskRow";
import {
  workspaceEmptyTextStyle,
  workspaceFilterButtonStyle,
  workspaceRootStyle,
  workspaceToolbarActionsStyle,
  workspaceToolbarStyle,
} from "./workspaceStyles";

export type WorkspaceBoardProps = WorkspaceCardBindings & {
  board: WorkspaceBoardData;
  recentSessions: WorkspaceRecentSession[];
  activeSessions: WorkspaceSessionSummary[];
  quickLaunchProjects: WorkspaceProjectTarget[];
  filter: WorkspaceBoardFilter;
  onFilterChange: (filter: WorkspaceBoardFilter) => void;
  onOpenProject: (rootId: string, nodeId: string) => void;
  onCreateTask: (rootId: string, nodeId: string) => void;
  onRefresh: () => void;
};

function SummarySection({ title, items, empty, isMobile, projectInfo, bindings, children }: {
  title: string;
  items: WorkspaceTaskItem[];
  empty: string;
  isMobile: boolean;
  projectInfo: (item: WorkspaceTaskItem) => { projectName: string; color: string | null };
  bindings: WorkspaceCardBindings;
  children?: React.ReactNode;
}) {
  const count = items.length + React.Children.count(children);
  return (
    <section style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
      <h2 style={{ margin: 0, color: "var(--text-primary)", fontSize: "13px", fontWeight: 750 }}>{title} <span style={{ color: "var(--text-secondary)", fontWeight: 500 }}>{count}</span></h2>
      {count ? (
        <div style={{ display: "grid", gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "repeat(auto-fill, minmax(min(100%, 270px), 1fr))", alignItems: "start", gap: "8px" }}>
          {items.map((item) => <WorkspaceTaskRow key={`${item.nodeId}::${item.root_id}::${item.task.id}`} item={item} {...projectInfo(item)} {...bindings} />)}
          {children}
        </div>
      ) : <div style={workspaceEmptyTextStyle}>{empty}</div>}
    </section>
  );
}

export function WorkspaceBoard({
  board, recentSessions, activeSessions, quickLaunchProjects, filter, onFilterChange, onOpenProject, onOpenTask, onOpenSession, onMove, sessionByKey, onCreateTask, onRefresh,
}: WorkspaceBoardProps) {
  const { t } = useI18n();
  const { isMobile } = useResponsive();
  const spin = useRefreshSpin(onRefresh);
  const projectsByTask = new Map(board.projects.flatMap((project) =>
    project.tasks.map((item) => [item, project] as const)));
  const allTasks = [...projectsByTask.keys()];
  const attentionTasks = allTasks.filter((item) => isTaskRequiringAttention(item.task));
  const runningTasks = allTasks.filter((item) => item.task.status === "running" && !isTaskRequiringAttention(item.task));
  const visibleSessions = filter === "blocked"
    ? activeSessions.filter((session) => session.state === "awaiting")
    : activeSessions;
  const awaitingSessions = visibleSessions.filter((session) => session.state === "awaiting");
  const runningSessions = visibleSessions.filter((session) => session.state === "running");
  const bindings = { onOpenTask, onOpenSession, onMove, sessionByKey };
  const projectInfo = (item: WorkspaceTaskItem) => {
    const project = projectsByTask.get(item);
    return { projectName: project?.rootName || item.root_name || item.root_id, color: project?.color || null };
  };

  return (
    <FloatingScroll scrollKey="workspace" style={workspaceRootStyle}>
      <div style={workspaceToolbarStyle}>
        <div style={{ display: "flex", flexWrap: "wrap", gap: "5px" }}>
          {([
            ["all", "task.workspaceFilterAll"],
            ["active", "task.workspaceFilterActive"],
            ["blocked", "task.workspaceFilterBlocked"],
          ] as const).map(([value, key]) => (
            <button key={value} type="button" aria-pressed={filter === value} onClick={() => onFilterChange(value)} style={workspaceFilterButtonStyle(filter === value)}>
              {t(key)}
            </button>
          ))}
        </div>
        <div style={workspaceToolbarActionsStyle}>
          <WorkspaceQuickLaunch projects={quickLaunchProjects} onPick={onCreateTask} />
          <button
            type="button"
            title={t("common.refresh")}
            aria-label={t("common.refresh")}
            onClick={() => { void spin.handleClick(); }}
            onMouseDown={() => spin.setPressed(true)}
            onMouseUp={() => spin.setPressed(false)}
            onMouseLeave={() => spin.setPressed(false)}
            style={{ height: "22px", width: "22px", borderRadius: "6px", border: "1px solid var(--border-color)", background: spin.pressed ? "var(--node-row-selected-bg)" : "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
          >
            <SyncIcon style={{ animation: spin.refreshing ? "mindfs-update-spin 0.8s linear infinite" : undefined }} />
          </button>
        </div>
      </div>

      {board.unreachableNodes.length > 0 ? (
        <div role="status" style={{ padding: "6px 8px", borderRadius: "6px", background: "var(--node-row-selected-bg)", color: "var(--text-secondary)", fontSize: "11px", lineHeight: 1.5 }}>
          {t("task.workspaceNodeUnreachable", { names: board.unreachableNodes.map((node) => node.name).join("、") })}
        </div>
      ) : null}

      {board.loading && board.projects.length === 0 ? <div style={workspaceEmptyTextStyle}>{t("task.loading")}</div> : null}

      <SummarySection title={t("task.workspaceAttention")} items={attentionTasks} empty={t("task.workspaceNoAttention")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
        {awaitingSessions.map((session) => <button key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} type="button" data-testid="workspace-session-summary" onClick={() => onOpenSession(session.sessionKey, session.rootId, "", session.nodeId)} style={{ minWidth: 0, display: "flex", flexDirection: "column", alignItems: "flex-start", gap: "3px", padding: "8px 10px", border: "1px solid var(--border-color)", borderRadius: "8px", background: "var(--panel-bg)", color: "var(--text-primary)", textAlign: "left", cursor: "pointer" }}><span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>{session.sessionTitle}</span><span style={{ color: "var(--text-secondary)", fontSize: "10px" }}>{session.projectName} · {t("task.workspaceAwaitingAnswer")}</span></button>)}
      </SummarySection>
      <SummarySection title={t("task.workspaceRunning")} items={runningTasks} empty={t("task.workspaceNoRunning")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
        {runningSessions.map((session) => <button key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} type="button" data-testid="workspace-session-summary" onClick={() => onOpenSession(session.sessionKey, session.rootId, "", session.nodeId)} style={{ minWidth: 0, display: "flex", flexDirection: "column", alignItems: "flex-start", gap: "3px", padding: "8px 10px", border: "1px solid var(--border-color)", borderRadius: "8px", background: "var(--panel-bg)", color: "var(--text-primary)", textAlign: "left", cursor: "pointer" }}><span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>{session.sessionTitle}</span><span style={{ color: "var(--text-secondary)", fontSize: "10px" }}>{session.projectName} · {t("task.workspaceRunningSession")}</span></button>)}
      </SummarySection>

      <section style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
        <h2 style={{ margin: 0, color: "var(--text-primary)", fontSize: "13px", fontWeight: 750 }}>{t("task.workspaceRecentSessions")}</h2>
        {recentSessions.length ? (
          <div style={{ display: "grid", gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "repeat(2, minmax(0, 1fr))", gap: "6px" }}>
            {recentSessions.map((session) => (
              <button key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} type="button" data-testid="workspace-recent-session" onClick={() => onOpenSession(session.sessionKey, session.rootId, session.taskId, session.nodeId)}
                style={{ minWidth: 0, display: "flex", flexDirection: "column", alignItems: "flex-start", gap: "3px", padding: "8px 10px", border: "1px solid var(--border-color)", borderRadius: "8px", background: "var(--panel-bg)", color: "var(--text-primary)", textAlign: "left", cursor: "pointer" }}>
                <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>{session.sessionTitle}</span>
                <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", color: "var(--text-secondary)", fontSize: "10px" }}>{session.projectName}</span>
              </button>
            ))}
          </div>
        ) : <div style={workspaceEmptyTextStyle}>{t("task.workspaceNoRecentSessions")}</div>}
      </section>

      <section style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
        <h2 style={{ margin: 0, color: "var(--text-primary)", fontSize: "13px", fontWeight: 750 }}>{t("task.workspaceProjects")}</h2>
        {board.projects.length ? (
          <div style={{ display: "grid", gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "repeat(2, minmax(0, 1fr))", gap: "6px" }}>
            {board.projects.map((group) => <WorkspaceProjectRow key={group.key} group={group} onOpen={onOpenProject} />)}
          </div>
        ) : !board.loading ? <div style={workspaceEmptyTextStyle}>{t("task.workspaceNoProjects")}</div> : null}
      </section>
    </FloatingScroll>
  );
}
