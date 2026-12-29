import React from "react";
import { useI18n } from "../../i18n";
import { useRefreshSpin } from "../../hooks";
import { useResponsive } from "../../app/appMisc";
import { isTaskRequiringAttention } from "../../app/appTask";
import { FloatingScroll } from "../common/FloatingScroll";
import { SyncIcon } from "../task/taskIcons";
import { ModeIcon } from "../agent/ModeIcon";
import type { WorkspaceBoard as WorkspaceBoardData, WorkspaceBoardFilter, WorkspaceProjectTarget, WorkspaceRecentSession, WorkspaceSessionSummary, WorkspaceTaskItem } from "../../shared/workspaceBoardTypes";
import { ProjectNavigation, type ProjectOption } from "../../layout/ProjectNavigation";
import { ProjectChatBadge } from "../../layout/ProjectChatBadge";
import { BottomSheet } from "../shell/BottomSheet";
import { useBackLayer } from "../../hooks/useBackLayer";
import { scopeKey } from "../../shared/scope";
import { WorkspaceProjectRow } from "./WorkspaceProjectRow";
import { WorkspaceQuickLaunch } from "./WorkspaceQuickLaunch";
import { workspaceProjectColor } from "./WorkspaceTaskMeta";
import { WorkspaceTaskRow, type WorkspaceCardBindings } from "./WorkspaceTaskRow";
import {
  workspaceEmptyTextStyle,
  workspaceFilterButtonStyle,
  workspaceRootStyle,
  workspaceToolbarActionsStyle,
  workspaceToolbarStyle,
} from "./workspaceStyles";

const panel: React.CSSProperties = {
  minWidth: 0, borderRadius: 12, padding: 12, border: "1px solid var(--border-color)",
  background: "var(--menu-solid-bg, var(--menu-bg))", display: "grid", alignContent: "start", gap: 10,
};
const heading: React.CSSProperties = { margin: 0, fontSize: 14, fontWeight: 650, color: "var(--text-color)" };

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
  const { t } = useI18n();
  const sessionCount = React.Children.count(children);
  const count = items.length + sessionCount;
  const groupLabel = (label: string, total: number) => (
    <h3 style={{ display: "flex", alignItems: "center", gap: 8, margin: "4px 0 0",
      fontSize: 12, fontWeight: 650, color: "var(--text-secondary)" }}>
      {label} {total}
      <span aria-hidden="true" style={{ flex: 1, height: 1, background: "color-mix(in srgb, var(--text-secondary) 32%, transparent)" }} />
    </h3>
  );
  const gridStyle: React.CSSProperties = { display: "grid", gridTemplateColumns: isMobile ? "repeat(2, minmax(0, 1fr))" : "repeat(auto-fit, minmax(min(100%, max(250px, 48%)), 1fr))", alignItems: "stretch", gridAutoRows: "1fr", gap: "8px" };
  return (
    <section style={isMobile ? { display: "grid", gap: 8 } : panel}>
      <h2 style={heading}>{title} <span style={{ color: "var(--text-secondary)", fontWeight: 500 }}>{count}</span></h2>
      {count ? (
        <>
          {items.length > 0 && <>
            {sessionCount > 0 && groupLabel(t("pr.tasksLabel"), items.length)}
            <div style={gridStyle} data-testid="workspace-task-grid">
              {items.map((item) => <WorkspaceTaskRow key={`${item.nodeId}::${item.root_id}::${item.task.id}`} item={item} {...projectInfo(item)} {...bindings} />)}
            </div>
          </>}
          {sessionCount > 0 && <>
            {groupLabel(t("view.chat"), sessionCount)}
            <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: 2 }} data-testid="workspace-session-grid">{children}</div>
          </>}
        </>
      ) : <div style={workspaceEmptyTextStyle}>{empty}</div>}
    </section>
  );
}

function WorkspaceSessionRow({ session, color, onOpenSession }: {
  color?: string | null;
  session: WorkspaceSessionSummary;
  onOpenSession: WorkspaceCardBindings["onOpenSession"];
}) {
  const { t } = useI18n();
  const awaiting = session.state === "awaiting";
  const status = t(awaiting ? "task.workspaceAwaitingAnswer" : "task.workspaceRunningSession");
  return (
    <button type="button" data-testid="workspace-session-summary"
      onClick={() => onOpenSession(session.sessionKey, session.rootId, "", session.nodeId)}
      title={session.sessionTitle}
      aria-label={[session.projectName, session.sessionTitle, status].join(" · ")}
      style={{ display: "flex", alignItems: "center", gap: 9, minWidth: 0, padding: "9px 8px",
        cursor: "pointer", textAlign: "left", border: 0, borderRadius: 6, minHeight: 40,
        background: "color-mix(in srgb, var(--text-secondary) 7%, transparent)", color: "var(--text-color)" }}>
      <ModeIcon type="chat" size={16} color={awaiting ? "var(--status-warn-text)" : "var(--accent-color)"} style={{ flexShrink: 0 }} />
      <span style={{ flex: 1, minWidth: 0, fontSize: 13, fontWeight: 500, lineHeight: "19px",
        whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" }}>{session.sessionTitle}</span>
      <span style={{ maxWidth: "30%", fontSize: 11, fontWeight: 650, color: workspaceProjectColor(color),
        whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" }}>{session.projectName}</span>
    </button>
  );
}

export function WorkspaceBoard({
  board, recentSessions, activeSessions, quickLaunchProjects, filter, onFilterChange, onOpenProject, onOpenTask, onOpenSession, onMove, sessionByKey, onCreateTask, onRefresh,
}: WorkspaceBoardProps) {
  const { t } = useI18n();
  const { isMobile } = useResponsive();
  const spin = useRefreshSpin(onRefresh);
  const navigation = React.useContext(ProjectNavigation);
  const [selection, setSelection] = React.useState("");
  const [sheet, setSheet] = React.useState(false);
  const close = () => setSheet(false);
  useBackLayer(sheet && isMobile, close);
  React.useEffect(() => { if (!isMobile) setSheet(false); }, [isMobile]);
  // Keep the picker independent of the status filter, including projects with only chats.
  const groups = new Map(board.projects.map(group => [group.key, group]));
  const options = new Map<string, ProjectOption>();
  for (const option of navigation?.projects || []) {
    const key = scopeKey(option.node, option.root);
    options.set(key, option);
    if (!groups.has(key)) groups.set(key, {
      key, rootId: option.root, nodeId: option.node, rootName: option.name, color: option.color || null, tasks: [],
    });
  }
  const selected = groups.get(selection);
  const selectedOption = options.get(selection);
  const matches = (item: { rootId: string; nodeId: string }) =>
    !selected || (item.rootId === selected.rootId && item.nodeId === selected.nodeId);
  const choose = (key: string) => { setSelection(key); close(); };
  const projectsByTask = new Map(board.projects.filter(matches).flatMap((project) =>
    project.tasks.map((item) => [item, project] as const)));
  const allTasks = [...projectsByTask.keys()];
  const attentionTasks = allTasks.filter((item) => isTaskRequiringAttention(item.task));
  const runningTasks = allTasks.filter((item) => item.task.status === "running" && !isTaskRequiringAttention(item.task));
  const scopedSessions = activeSessions.filter(matches);
  const visibleSessions = filter === "blocked" ? scopedSessions.filter(session => session.state === "awaiting") : scopedSessions;
  const recent = recentSessions.filter(matches);
  const awaitingSessions = visibleSessions.filter((session) => session.state === "awaiting");
  const runningSessions = visibleSessions.filter((session) => session.state === "running");
  const bindings = { onOpenTask, onOpenSession, onMove, sessionByKey };
  const projectInfo = (item: WorkspaceTaskItem) => {
    const project = projectsByTask.get(item);
    return { projectName: project?.rootName || item.root_name || item.root_id, color: project?.color || null };
  };

  const picker = (
    <section style={{ ...panel, gridTemplateColumns: "minmax(0, 1fr)", maxHeight: isMobile ? "100%" : "45vh", overflowY: "auto", gap: 4, flex: 1, boxSizing: "border-box" }}>
      <h2 style={heading}>{t("task.workspaceProjects")}</h2>
      <button type="button" aria-pressed={!selected} onClick={() => choose("")}
        style={{ ...workspaceFilterButtonStyle(!selected), height: 34, textAlign: "left" }}>{t("task.workspaceAllProjects")}</button>
      {Array.from(groups.values(), group => (
        <WorkspaceProjectRow key={group.key} group={group} option={options.get(group.key)}
          selected={selected?.key === group.key} onSelect={() => choose(group.key)} onOpen={onOpenProject} />
      ))}
    </section>
  );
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
          <WorkspaceQuickLaunch projects={selected ? [selected] : quickLaunchProjects} onPick={onCreateTask} />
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

      {isMobile && (
        <div style={{ ...panel, display: "flex", alignItems: "center", justifyContent: "space-between", padding: "4px 10px" }}>
          <button type="button" aria-haspopup="dialog" aria-expanded={sheet} onClick={() => setSheet(true)}
            style={{ ...workspaceFilterButtonStyle(false), height: 36, minWidth: 0, border: 0, display: "flex", alignItems: "center", gap: 6 }}>
            <span style={{ overflow: "hidden", textOverflow: "ellipsis" }}>
              {selected ? selectedOption?.nodeName || t("task.workspaceSelectProject") : t("task.workspaceAllProjects")}
            </span>
            <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="M2 4l4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.5" /></svg>
          </button>
          {selected && <ProjectChatBadge rootId={selected.rootId} nodeId={selected.nodeId} rootDisplayName={selectedOption?.name || selected.rootName} rootColor={selected.color} maxWidth="60%" />}
          <BottomSheet isOpen={sheet} onClose={close}>
            <div role="dialog" aria-label={t("task.workspaceProjects")} style={{ display: "flex", width: "100%" }}>{picker}</div>
          </BottomSheet>
        </div>
      )}
      <div style={{ display: "grid", gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "minmax(0, 1fr) clamp(244px, 28%, 330px)", alignItems: "start", gap: 16 }}>
        <div style={{ display: "grid", minWidth: 0, gap: 16 }}>
          <SummarySection title={t("task.workspaceAttention")} items={attentionTasks} empty={t("task.workspaceNoAttention")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
            {awaitingSessions.map((session) => <WorkspaceSessionRow key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} session={session} color={groups.get(scopeKey(session.nodeId, session.rootId))?.color} onOpenSession={onOpenSession} />)}
          </SummarySection>
          <SummarySection title={t("task.workspaceRunning")} items={runningTasks} empty={t("task.workspaceNoRunning")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
            {runningSessions.map((session) => <WorkspaceSessionRow key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} session={session} color={groups.get(scopeKey(session.nodeId, session.rootId))?.color} onOpenSession={onOpenSession} />)}
          </SummarySection>
        </div>
        <aside style={{ display: "grid", gap: 16, minWidth: 0 }}>
          {!isMobile && picker}
          <section style={panel}>
            <h2 style={heading}>{t("task.workspaceRecentSessions")}</h2>
            {recent.length ? (
              <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: "6px" }}>
                {recent.map((session) => (
                  <button key={`${session.nodeId}::${session.rootId}::${session.sessionKey}`} type="button" data-testid="workspace-recent-session" onClick={() => onOpenSession(session.sessionKey, session.rootId, session.taskId, session.nodeId)}
                    style={{ minWidth: 0, display: "flex", flexDirection: "column", alignItems: "flex-start", gap: "3px", padding: "8px 10px", border: "1px solid var(--border-color)", borderRadius: "8px", background: "var(--panel-bg)", color: "var(--text-primary)", textAlign: "left", cursor: "pointer" }}>
                    <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>{session.sessionTitle}</span>
                    <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", color: "var(--text-secondary)", fontSize: "10px" }}>{session.projectName}</span>
                  </button>
                ))}
              </div>
            ) : <div style={workspaceEmptyTextStyle}>{t("task.workspaceNoRecentSessions")}</div>}
          </section>
        </aside>
      </div>
    </FloatingScroll>
  );
}
