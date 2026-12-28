import { useRouterMode } from "../../hooks/useRouterMode";
import { projectInputLabel, projectRows, projectTurnNotice } from "./projectChatRows";
import type { KanbanTask } from "../../shared/taskTypes";
import { ProjectTaskRecovery } from "./ProjectTaskRecovery";
import { createPortal } from "react-dom";
import { useContext, useMemo, useState, type ReactNode } from "react";
import { ProjectWorkspaceHeader } from "../../layout/ProjectWorkspaceHeader";
import { useI18n } from "../../i18n";
import { SessionViewer } from "../session/SessionViewer";
import { ActionBar } from "../action/ActionBar";
import { ProjectPlanRow } from "./ProjectPlanRow";
import { ManagedTaskList } from "./ManagedTaskList";
import { useProjectWorkspace } from "./useProjectWorkspace";
import "./projectWorkspace.css";

type WorkspaceProps = {
  root: string;
  node: string;
  name: string;
  mobile: boolean;
  counts?: { done: number; total: number };
  children: ReactNode;
  tasks?: KanbanTask[];
  taskFirstInputById?: Record<string, string>;
  onOpenTask?: (task: KanbanTask) => void;
  onTaskChanged?: () => void;
};

export function ProjectWorkspace(props: WorkspaceProps) {
  if (!props.node) return <>{props.children}</>;
  return <NodeWorkspace key={JSON.stringify([props.node, props.root])} {...props} />;
}

function NodeWorkspace({ root, node, name, mobile, counts, children, tasks, taskFirstInputById, onOpenTask, onTaskChanged }: WorkspaceProps) {
  const { t } = useI18n();
  // Mount the editor on first open, then keep its selection and draft across view switches.
  const { selected, setSelected } = useRouterMode(root, node);
  const [recovery, setRecovery] = useState<string | null>(null);
  const mode = selected ?? "board";
  const visible = mode !== "board";
  const w = useProjectWorkspace(root, node, visible, onTaskChanged);
  const showBoard = mode === "board" || (!mobile && mode === "split");
  const header = useContext(ProjectWorkspaceHeader);
  const [edit, setEdit] = useState<{ id: number; content: string } | null>(null);
  const { view } = w;
  const unverified = w.history.some(msg => msg.state === "unverified");
  const key = JSON.stringify(["project", node, root]);
  const [agent, ...model] = (view?.model || "router").split(" ");
  const options = useMemo(() => (view?.agents ?? []).map(a => ({
    name: a.name, default_model_id: a.default_model_id, installed: true, available: true, models: a.models ?? [],
  })), [view?.agents]);
  const projectAgent = options.length ? {
    options,
    disabled: w.busy || w.error === "load",
    selectEffort: (effort = "") => {
      if (!w.busy) w.selectNext(w.queued?.agent ?? agent, w.queued?.model ?? model.join(" "), effort);
    },
    select: (next: string, id = "") => {
      if (!w.busy) w.selectNext(next, id);
    },
  } : undefined;
  const exchanges = useMemo(() => {
    const rows = w.history.flatMap(msg => projectRows(msg, msg.tools));
    if (w.sending) rows.push(...projectRows(w.sending));
    return rows;
  }, [w.history, w.sending]);
  const turnNotices = w.history.flatMap((msg, idx) => {
    if (msg.id !== w.stopId && idx !== w.history.length - 1) return [];
    const notice = projectTurnNotice(msg);
    return notice ? [{ id: msg.id, excerpt: msg.body, ...notice }] : [];
  });
  const sending = w.sending?.state === "sending";
  const activity = !sending && w.error !== "load" && w.stopId ? view?.activity : undefined;
  const awaiting = activity === "awaiting";
  const session = useMemo(() => ({
    key, name, agent, model: view?.model.split(" ").slice(1).join(" "), _nodeId: node, exchanges, pending: w.awaiting && !awaiting,
  }), [key, name, agent, view?.model, node, exchanges, w.awaiting, awaiting]);
  const input = projectInputLabel(view?.session_status);
  const canSend = Boolean(view) && !w.busy && w.error !== "load";
  const controls = (
    <div className="pr-tabs">
      <div role="group" aria-label={t("pr.display")}>
        <button type="button" aria-pressed={mode === "board"} onClick={() => setSelected("board")}>
          {t("pr.board")}
        </button>
        {!mobile && (
          <button type="button" aria-pressed={mode === "split"} onClick={() => setSelected("split")}>
            {t("pr.split")}
          </button>
        )}
        <button type="button" aria-pressed={mode === "chat" || (mobile && visible)} onClick={() => setSelected("chat")}>
          {t("pr.chat")}
        </button>
      </div>
    </div>
  );
  return (
    <div className="pr-workspace">
      {header ? createPortal(controls, header) : header === undefined && controls}
      <div className="pr-panes">
        {selected && <aside hidden={!visible} className="pr-panel" style={{ flexBasis: showBoard ? w.width + "%" : "100%" }}>
          {(view || unverified || w.error) && (
            <div className="pr-head">
              {view && <ProjectPlanRow root={root} plan={view} counts={counts}
                onRecovery={tasks?.length ? () => setRecovery("") : undefined} />}
              {view && <ManagedTaskList root={root} node={node} tasks={tasks || []} pilots={view.pilots}
                firstInputs={taskFirstInputById} onOpenTask={onOpenTask} onRecovery={id => setRecovery(id)} />}
              {visible && recovery !== null && <ProjectTaskRecovery key={recovery} root={root} node={node} tasks={tasks || []} initialTaskId={recovery}
                close={() => setRecovery(null)} onChanged={() => { onTaskChanged?.(); void w.refresh(); }} />}
              {!w.awaiting && w.history[w.history.length - 1]?.state === "stopped" && <p role="status">{t("pr.msg.stopped")}</p>}
              {w.stopId && !w.replyPending && !turnNotices.some(item => item.id === w.stopId) && <p role="status">{t("pr.phase.unknownHint")}<button type="button" onClick={() => void w.stop()}>{t("pr.stopUnknown")}</button></p>}
              {w.queued && <p role="status">{t("pr.nextModel", { model: [w.queued.agent, w.queued.model, w.queued.effort].filter(Boolean).join(" ") })}
                <button type="button" className="pr-older" onClick={w.cancelNext}>{t("common.cancel")}</button>
              </p>}
              {turnNotices.map(item => <p className="pr-turn-notice" data-warning={item.key.startsWith("pr.phase.unknown") || item.key.startsWith("pr.phase.failed")} role="status" key={item.id}>
                <span className="pr-turn-notice-message">{item.excerpt}</span>
                <span>{t(item.key as Parameters<typeof t>[0])}{item.elapsedSeconds !== undefined ? ` · ${item.elapsedSeconds < 60 ? t("pr.elapsed.seconds", { count: item.elapsedSeconds }) : t("pr.elapsed.minutes", { count: Math.floor(item.elapsedSeconds / 60) })}` : ""}</span>
                {item.key.startsWith("pr.phase.unknown") && item.id === w.stopId && !w.sending && <button type="button" onClick={() => void w.stop()}>{t("pr.stopUnknown")}</button>}
              </p>)}
              {unverified && <p role="alert">{t("pr.msg.unverified")}</p>}
              {w.error && <p role="alert">
                {t(w.error === "write" ? (w.failedAction === "select_agent" ? "pr.modelFailed" : w.failedAction === "stop" ? "pr.stopFailed" : "pr.failed") : w.denied ? `pr.${w.denied}` : "pr.loadError")}
                {w.error === "load" && <button onClick={() => void w.refresh()}>{t("common.retry")}</button>}
              </p>}
            </div>
          )}
          <SessionViewer
            interactionMode="drawer"
            rootId={root}
            session={session}
            presence={awaiting ? "awaiting" : undefined}
            loading={!view && !w.error}
            agents={options}
            externalHistory={{
              status: view?.session_status,
              sending,
              activity: activity && activity !== "awaiting" ? { kind: activity } : undefined,
              inputLabel: input ? t("pr.turnInput", { count: input }) : undefined,
              before: w.nextBefore ? (
                <button className="pr-older" disabled={w.busy} onClick={() => void w.refresh(w.nextBefore)}>
                  {t("pr.older")}
                </button>
              ) : null,
            }}
            onEditUserMessage={(content) => setEdit(prev => ({ id: (prev?.id ?? 0) + 1, content }))}
          />
          <ActionBar
            currentRootId={root}
            currentSession={{ key, session_key: view?.session_key, pending: !!w.stopId && w.replyPending && !w.sending && canSend, name, type: "chat", agent, model: session.model, effort: view?.effort, projectAgent, root_id: root, projectNodeId: node, projectCompact: w.awaiting ? view?.session_status?.compact : undefined }}
            status={canSend ? "connected" : "disconnected"}
            editDraftRequest={edit}
            inputHistory={w.history.map(msg => msg.body).filter(body => body.trim())}
            mobileEnterKeySends={w.mobileEnterKeySends}
            sendShortcut={w.sendShortcut}
            onSendMessage={w.send}
            onCancelCurrentTurn={w.stop}
          />
        </aside>}
        {visible && showBoard && (
          <div
            className="pr-divider"
            role="separator"
            tabIndex={0}
            aria-label={t("pr.width")}
            aria-orientation="vertical"
            aria-valuemin={25}
            aria-valuemax={68}
            aria-valuenow={w.width}
            onPointerDown={(e) => e.currentTarget.setPointerCapture(e.pointerId)}
            onPointerMove={(e) => {
              if (!e.currentTarget.hasPointerCapture(e.pointerId)) return;
              const rect = e.currentTarget.parentElement!.getBoundingClientRect();
              w.setWidth(Math.max(25, Math.min(68, Math.round((100 * (e.clientX - rect.left)) / rect.width))));
            }}
            onKeyDown={(e) => {
              if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
              e.preventDefault();
              w.setWidth(Math.max(25, Math.min(68, w.width + (e.key === "ArrowLeft" ? -2 : 2))));
            }}
          />
        )}
        <div className="pr-board" hidden={!showBoard}>
          {children}
        </div>
      </div>
    </div>
  );
}
