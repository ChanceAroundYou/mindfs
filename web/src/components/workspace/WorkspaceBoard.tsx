import React from "react";
import { useI18n } from "../../i18n";
import { useRefreshSpin } from "../../hooks";
import { useResponsive } from "../../app/appMisc";
import { isTaskRequiringAttention } from "../../app/appTask";
import { FloatingScroll } from "../common/FloatingScroll";
import { SyncIcon } from "../task/taskIcons";
import { SessionCardIcon } from "../session/SessionCardIcon";
import { formatTime } from "../session/sessionCardHelpers";
import { workspaceVisitKey } from "../../shared/workspaceBoardTypes";
import type { WorkspaceBoard as WorkspaceBoardData, WorkspaceProjectTarget, WorkspaceRecentSession, WorkspaceSessionSummary, WorkspaceTaskItem } from "../../shared/workspaceBoardTypes";
import { ProjectNavigation, type ProjectOption } from "../../layout/ProjectNavigation";
import { ProjectChatBadge } from "../../layout/ProjectChatBadge";
import { BottomSheet } from "../shell/BottomSheet";
import { useBackLayer } from "../../hooks/useBackLayer";
import { scopeKey } from "../../shared/scope";
import { unreadCompletedSubscribe, unreadKey } from "../../shared/unreadCompleted";
import { useSessionActivity } from "../../shared/sessionActivity";
import { scopeSessionKey } from "../../shared/scope";
import { WorkspaceProjectRow } from "./WorkspaceProjectRow";
import { WorkspaceQuickLaunch } from "./WorkspaceQuickLaunch";
import { workspaceProjectColor } from "./WorkspaceTaskMeta";
import { WorkspaceTaskRow, type WorkspaceCardBindings } from "./WorkspaceTaskRow";
import {
  workspaceEmptyTextStyle,
  workspaceFilterButtonStyle,
  workspaceRootStyle,
  workspaceToolbarActionsStyle,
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
  onOpenProject: (rootId: string, nodeId: string) => void;
  onCreateTask: (rootId: string, nodeId: string) => void;
  onRefresh: () => void;
};

const sessionGrid: React.CSSProperties = {
  display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(min(100%, 340px), 1fr))", gap: "6px 8px",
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
  const sessionCount = React.Children.count(children);
  const count = items.length + sessionCount;
  const gridStyle: React.CSSProperties = { display: "grid", gridTemplateColumns: isMobile ? "repeat(2, minmax(0, 1fr))" : "repeat(auto-fill, minmax(min(100%, 300px), 1fr))", alignItems: "stretch", gridAutoRows: "1fr", gap: "8px" };
  return (
    <section style={isMobile ? { display: "grid", gap: 8 } : panel}>
      <h2 style={heading}>{title} <span style={{ color: "var(--text-secondary)", fontWeight: 500 }}>{count}</span></h2>
      {count ? (
        <>
          {items.length > 0 && (
            <div style={gridStyle} data-testid="workspace-task-grid">
              {items.map((item) => <WorkspaceTaskRow key={`${item.nodeId}::${item.root_id}::${item.task.id}`} item={item} {...projectInfo(item)} {...bindings} />)}
            </div>
          )}
          {sessionCount > 0 && (
            <div style={sessionGrid} data-testid="workspace-session-grid">{children}</div>
          )}
        </>
      ) : <div style={workspaceEmptyTextStyle}>{empty}</div>}
    </section>
  );
}

function WorkspaceSessionRow({ session, color, onOpenSession }: {
  color?: string | null;
  session: WorkspaceSessionSummary | WorkspaceRecentSession;
  onOpenSession: WorkspaceCardBindings["onOpenSession"];
}) {
  const { t, locale } = useI18n();
  const recent = "visitedAt" in session;
  const activity = useSessionActivity(scopeSessionKey(session.nodeId, session.rootId, session.sessionKey));
  const parked = activity?.kind === "scheduled_wait" || activity?.kind === "waiting";
  const time = recent ? session.visitedAt : session.session.updated_at || session.session.created_at || "";
  const status = recent ? "" : t(session.state === "awaiting" ? "task.workspaceAwaitingAnswer" : session.state === "unread" ? "sessionList.unreadCompleted" : "task.workspaceRunningSession");
  const truncate: React.CSSProperties = { whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" };
  return (
    <button type="button" data-testid={recent ? "workspace-recent-session" : "workspace-session-summary"}
      onClick={() => onOpenSession(session.sessionKey, session.rootId, recent ? session.taskId : "", session.nodeId)}
      title={session.sessionTitle}
      aria-label={[session.projectName, session.sessionTitle, status].filter(Boolean).join(" · ")}
      style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0, padding: "8px",
        cursor: "pointer", textAlign: "left", border: "1px solid var(--border-color)", borderRadius: 8, minHeight: 40,
        background: panel.background, color: "var(--text-color)" }}>
      <SessionCardIcon session={session.session} isSubagent={!!session.session.parent_session_key}
        isSearchResult={false} nodeColor={color || undefined} />
      <span style={{ ...truncate, maxWidth: "30%", fontSize: 12, fontWeight: 650, color: workspaceProjectColor(color) }}>{session.projectName}</span>
      <span style={{ ...truncate, flex: 1, fontSize: 13, fontWeight: 500 }}>{session.sessionTitle}</span>
      {!recent && session.state !== "unread" ? (
        <span aria-label={status} title={status} style={{ width: 8, height: 8, borderRadius: "999px", flexShrink: 0, border: `1.5px solid ${color || "var(--accent-color)"}`, background: session.state === "running" && !parked ? (color || "var(--accent-color)") : "transparent", animation: "mindfs-hollow-pulse 2.2s ease-in-out infinite" }} />
      ) : null}
      {!recent && session.state === "unread" ? (
        <span aria-label={status} title={status} style={{ color: color || "var(--accent-color)", display: "inline-flex", flexShrink: 0, alignItems: "center" }}>
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12" /></svg>
        </span>
      ) : null}
      <time dateTime={time} style={{ flexShrink: 0, fontSize: 11, color: "var(--text-secondary)" }}>{formatTime(time, locale, t("time.justNow"))}</time>
    </button>
  );
}

export function WorkspaceBoard({
  board, recentSessions, activeSessions, quickLaunchProjects, onOpenProject, onOpenTask, onOpenSession, onMove, sessionByKey, onCreateTask, onRefresh,
}: WorkspaceBoardProps) {
  const { t } = useI18n();
  const [unreadCompleted, setUnreadCompleted] = React.useState<Set<string>>(() => new Set());
  React.useEffect(() => unreadCompletedSubscribe(setUnreadCompleted), []);
  const { isMobile } = useResponsive();
  const spin = useRefreshSpin(onRefresh);
  const navigation = React.useContext(ProjectNavigation);
  const [selection, setSelection] = React.useState<Set<string> | null>(null);
  const [sheet, setSheet] = React.useState(false);
  const close = () => setSheet(false);
  useBackLayer(sheet && isMobile, close);
  React.useEffect(() => { if (!isMobile) setSheet(false); }, [isMobile]);
  // Keep projects with only conversations selectable.
  const groups = new Map(board.projects.map(group => [group.key, group]));
  const options = new Map<string, ProjectOption>();
  for (const option of navigation?.projects || []) {
    const key = scopeKey(option.node, option.root);
    options.set(key, option);
    if (!groups.has(key)) groups.set(key, {
      key, rootId: option.root, nodeId: option.node, rootName: option.name, color: option.color || null, tasks: [],
    });
  }
  const matches = (item: { rootId: string; nodeId: string }) =>
    selection === null || selection.has(scopeKey(item.nodeId, item.rootId));
  const chosen = Array.from(groups.values()).filter(matches);
  const selected = chosen.length === 1 ? chosen[0] : undefined;
  const selectedOption = selected && options.get(selected.key);
  const toggle = (key: string) => {
    const next = new Set(selection ?? groups.keys());
    if (next.has(key)) next.delete(key);
    else next.add(key);
    setSelection(next.size === groups.size && [...groups.keys()].every(k => next.has(k)) ? null : next);
  };
  const invert = () => {
    const next = new Set([...groups.keys()].filter(key => selection && !selection.has(key)));
    setSelection(next.size === groups.size ? null : next);
  };
  const projectsByTask = new Map(board.projects.filter(matches).flatMap((project) =>
    project.tasks.map((item) => [item, project] as const)));
  const allTasks = [...projectsByTask.keys()];
  const isUnreadTask = (item: WorkspaceTaskItem) => unreadCompleted.has(unreadKey(item.nodeId, item.root_id, `task:${item.task.id}`));
  const attentionTasks = allTasks.filter((item) => isTaskRequiringAttention(item.task) || isUnreadTask(item));
  const runningTasks = allTasks.filter((item) => item.task.status === "running" && !isTaskRequiringAttention(item.task) && !isUnreadTask(item));
  const sessionsByProject = new Map<string, number>();
  for (const session of activeSessions) {
    const key = scopeKey(session.nodeId, session.rootId);
    sessionsByProject.set(key, (sessionsByProject.get(key) || 0) + 1);
  }
  const visibleSessions = activeSessions.filter(matches);
  const recent = recentSessions.filter(matches);
  const awaitingSessions = visibleSessions.filter((session) => session.state === "awaiting" || session.state === "unread");
  const runningSessions = visibleSessions.filter((session) => session.state === "running");
  const bindings = { onOpenTask, onOpenSession, onMove, sessionByKey };
  const projectInfo = (item: WorkspaceTaskItem) => {
    const project = projectsByTask.get(item);
    return { projectName: project?.rootName || item.root_name || item.root_id, color: project?.color || null };
  };

  const sessionRow = (session: WorkspaceSessionSummary | WorkspaceRecentSession) => (
    <WorkspaceSessionRow key={workspaceVisitKey(session)} session={session}
      color={groups.get(scopeKey(session.nodeId, session.rootId))?.color} onOpenSession={onOpenSession} />
  );
  const picker = (
    <section style={{ ...panel, gridTemplateColumns: "minmax(0, 1fr)", maxHeight: isMobile ? "75dvh" : "80dvh",
      gridTemplateRows: "auto auto minmax(0, 1fr)", gap: 6, flex: 1, boxSizing: "border-box" }}>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
        <h2 style={heading}>{t("task.workspaceProjects")} · {chosen.length}/{groups.size}</h2>
        {isMobile && selected && <ProjectChatBadge rootId={selected.rootId} nodeId={selected.nodeId} rootDisplayName={selectedOption?.name || selected.rootName} rootColor={selected.color} maxWidth="60%" />}
      </div>
      <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
        <button type="button" style={workspaceFilterButtonStyle(selection === null)} onClick={() => setSelection(null)}>{t("task.workspaceSelectAll")}</button>
        <button type="button" style={workspaceFilterButtonStyle(false)} onClick={invert}>{t("task.workspaceInvert")}</button>
        <button type="button" style={workspaceFilterButtonStyle(false)} onClick={() => setSelection(new Set())}>{t("task.workspaceClear")}</button>
        {isMobile && <button type="button" style={workspaceFilterButtonStyle(false)} onClick={close}>{t("task.workspaceDone")}</button>}
      </div>
      <div style={{ overflowY: "auto" }}>
        {Array.from(groups.values(), group => (
          <WorkspaceProjectRow key={group.key} group={group} option={options.get(group.key)}
            selected={matches(group)} sessionCount={sessionsByProject.get(group.key) ?? 0}
            onSelect={() => toggle(group.key)} onSelectOnly={() => setSelection(new Set([group.key]))} onOpen={onOpenProject} />
        ))}
      </div>
    </section>
  );
  return (
    <FloatingScroll scrollKey="workspace" style={workspaceRootStyle}>
      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
        {isMobile && (
          <button type="button" aria-haspopup="dialog" aria-expanded={sheet} onClick={() => setSheet(true)}
            style={{ ...workspaceFilterButtonStyle(false), height: 32, minWidth: 0, border: 0, padding: 0, display: "flex", alignItems: "center", gap: 6 }}>
            <span style={{ overflow: "hidden", textOverflow: "ellipsis" }}>
              {selection === null ? t("task.workspaceAllProjects") : t("task.workspaceSelectedCount", { count: chosen.length })}
            </span>
            <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="M2 4l4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.5" /></svg>
          </button>
        )}
        <div style={workspaceToolbarActionsStyle}>
          <WorkspaceQuickLaunch projects={selection === null ? quickLaunchProjects : chosen} onPick={onCreateTask} />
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
      {isMobile && (
        <BottomSheet isOpen={sheet} onClose={close}>
          <div role="dialog" aria-label={t("task.workspaceProjects")} style={{ display: "flex", width: "100%" }}>{picker}</div>
        </BottomSheet>
      )}

      {board.unreachableNodes.length > 0 ? (
        <div role="status" style={{ padding: "6px 8px", borderRadius: "6px", background: "var(--node-row-selected-bg)", color: "var(--text-secondary)", fontSize: "11px", lineHeight: 1.5 }}>
          {t("task.workspaceNodeUnreachable", { names: board.unreachableNodes.map((node) => node.name).join("、") })}
        </div>
      ) : null}

      {board.loading && board.projects.length === 0 ? <div style={workspaceEmptyTextStyle}>{t("task.loading")}</div> : null}

      <div style={{ display: "grid", gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "minmax(0, 1fr) clamp(244px, 28%, 330px)", alignItems: "start", gap: 16 }}>
        <div style={{ display: "grid", minWidth: 0, gap: 16 }}>
          <SummarySection title={t("task.workspaceAttention")} items={attentionTasks} empty={t("task.workspaceNoAttention")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
            {awaitingSessions.map(sessionRow)}
          </SummarySection>
          <SummarySection title={t("task.workspaceRunning")} items={runningTasks} empty={t("task.workspaceNoRunning")} isMobile={isMobile} projectInfo={projectInfo} bindings={bindings}>
            {runningSessions.map(sessionRow)}
          </SummarySection>
          <section style={isMobile ? { display: "grid", gap: 8 } : panel}>
            <h2 style={heading}>{t("task.workspaceRecentSessions")} {recent.length}</h2>
            {recent.length ? <div style={sessionGrid}>{recent.map(sessionRow)}</div>
              : <div style={workspaceEmptyTextStyle}>{t("task.workspaceNoRecentSessions")}</div>}
          </section>
        </div>
        {!isMobile && <aside style={{ minWidth: 0 }}>{picker}</aside>}
      </div>
    </FloatingScroll>
  );
}
