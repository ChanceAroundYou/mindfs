import { useProjectAccent } from "../../layout/ProjectNavigation";
import { projectAccentStyle } from "../../shared/styles";
import { useRouterMode } from "../../hooks/useRouterMode";
import { projectInputLabel, projectRows } from "./projectChatRows";
import type { KanbanTask } from "../../shared/taskTypes";
import { createPortal } from "react-dom";
import { useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ProjectWorkspaceHeader } from "../../layout/ProjectWorkspaceHeader";
import { useI18n, type MessageKey } from "../../i18n";
import { SessionViewer } from "../session/DeferredSessionViewer";
import { ActionBar } from "../action/ActionBar";
import { ProjectPlanRow } from "./ProjectPlanRow";
import { ManagedTaskList } from "./ManagedTaskList";
import { latestReplyNotice, useProjectWorkspace } from "./useProjectWorkspace";
import { useReportError } from "../../hooks/useReportError";
import "./projectWorkspace.css";

type WorkspaceProps = {
  root: string;
  rootColor: string | null;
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

function NodeWorkspace({ root, rootColor: fallbackColor, node, name, mobile, counts, children, tasks, taskFirstInputById, onOpenTask, onTaskChanged }: WorkspaceProps) {
  const { t } = useI18n();
  const rootColor = useProjectAccent(root, node, fallbackColor);
  // Mount the editor on first open, then keep its selection and draft across view switches.
  const { selected, setSelected } = useRouterMode(root, node);
  const mode = selected ?? "board";
  const visible = mode !== "board";
  const w = useProjectWorkspace(root, node, visible, onTaskChanged);
  const showBoard = mode === "board" || (!mobile && mode === "split");
  const header = useContext(ProjectWorkspaceHeader);
  const [edit, setEdit] = useState<{ id: number; content: string } | null>(null);
  const { view } = w;
  const key = JSON.stringify(["project", node, root]);
  const [agent, ...model] = (view?.model || "router").split(" ");
  const options = useMemo(() => (view?.agents ?? []).map(a => ({
    name: a.name, default_model_id: a.default_model_id, supports_fast_service: a.supports_fast_service,
    default_fast_service: a.default_fast_service, installed: true, available: true, models: a.models ?? [],
  })), [view?.agents]);
  const nextAgent = w.queued?.agent ?? agent;
  const nextModel = w.queued?.model ?? model.join(" ");
  const fastService = w.queued?.fast_service ?? (nextAgent === agent ? view?.fast_service : undefined)
    ?? options.find(a => a.name === nextAgent)?.default_fast_service;
  const projectAgent = options.length ? {
    options, fastService,
    disabled: w.busy || w.error === "load",
    queued: w.queued ? { label: t("pr.nextModel", { model: [w.queued.agent, w.queued.model, w.queued.effort].filter(Boolean).join(" ") }), cancel: w.cancelNext } : undefined,
    selectEffort: (effort = "") => {
      if (!w.busy) w.selectNext(nextAgent, nextModel, { effort });
    },
    selectFastService: (fast?: "" | "on" | "off") => {
      if (fast && !w.busy) w.selectNext(nextAgent, nextModel, { fast_service: fast });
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
  const sending = w.sending?.state === "sending";
  const activity = !sending && w.error !== "load" && w.stopId && w.replyPending ? view?.activity : undefined;
  const awaiting = activity === "awaiting";
  const replyNotice = latestReplyNotice(w.history, sending || w.busy || !!view?.internal_turn || !!activity || w.replyPending);
  const session = useMemo(() => ({
    key, name, agent, model: view?.model.split(" ").slice(1).join(" "), _nodeId: node, exchanges, pending: w.awaiting && !awaiting,
  }), [key, name, agent, view?.model, node, exchanges, w.awaiting, awaiting]);
  const input = projectInputLabel(view?.session_status);
  const canSend = Boolean(view) && !w.busy && w.error !== "load";
  const reportError = useReportError();
  const reportedError = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!w.error) { reportedError.current = undefined; return; }
    const signature = [w.error, w.failedAction, w.denied].join(":");
    if (reportedError.current === signature) return;
    reportedError.current = signature;
    const message: MessageKey = w.error === "write"
      ? (w.failedAction === "select_agent" ? "pr.modelFailed" : w.failedAction === "stop" ? "pr.stopFailed" : "pr.failed")
      : w.denied ? `pr.${w.denied}` : "pr.loadError";
    reportError("task.action_failed", t(message), w.error === "load" ? { retryAction: async () => { await w.refresh(); } } : { recoverable: false });
  }, [w.error, w.failedAction, w.denied, w.refresh, t, reportError]);
  const controls = (
    <div className="pr-tabs" style={projectAccentStyle(rootColor)} data-mobile={mobile || undefined}>
      <div role="group" aria-label={t("pr.display")}>
        <button type="button" className="project-header-action" aria-pressed={mode === "board"} onClick={() => setSelected("board")}>
          {t("pr.board")}
        </button>
        {!mobile && (
          <button type="button" className="project-header-action" aria-pressed={mode === "split"} onClick={() => setSelected("split")}>
            {t("pr.split")}
          </button>
        )}
        <button type="button" className="project-header-action" aria-pressed={mode === "chat" || (mobile && visible)} onClick={() => setSelected("chat")}>
          {t("pr.chat")}
        </button>
      </div>
    </div>
  );
  return (
    <div className="pr-workspace" style={projectAccentStyle(rootColor)}>
      {header ? createPortal(controls, header) : header === undefined && controls}
      <div className="pr-panes">
        {selected && <aside hidden={!visible} className="pr-panel" data-chat-drop-scope data-chat-drop-target style={{ position: "relative", flexBasis: showBoard ? w.width + "%" : "100%" }}>
          {view && (
            <div className="pr-head">
              <ManagedTaskList root={root} node={node} tasks={tasks || []} managedTasks={view.managed_tasks} projectID={view.project_id}
                firstInputs={taskFirstInputById} onOpenTask={onOpenTask} />
              <ProjectPlanRow root={root} plan={view} counts={counts} />
            </div>
          )}
          <SessionViewer
            interactionMode="drawer"
            rootId={root}
            rootColor={rootColor}
            session={session}
            presence={awaiting ? "awaiting" : undefined}
            loading={!view && !w.error}
            agents={options}
            externalHistory={{
              readingKey: key,
              olderCursor: w.nextBefore > 0 ? String(w.nextBefore) : undefined,
              loadOlder: w.nextBefore > 0 && !w.busy
                ? () => w.refresh(w.nextBefore, undefined, true)
                : undefined,
              visible,
              status: view?.session_status,
              backgroundActive: !!view?.internal_turn,
              sending,
              statusNotice: replyNotice ? t(`session.projectReply.${replyNotice}`) : undefined,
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
            rootColor={rootColor}
            currentSession={{ key, session_key: view?.session_key, pending: !!w.stopId && w.replyPending && !w.sending && canSend, name, type: "chat",
              agent: nextAgent, model: nextModel, effort: w.queued ? w.queued.effort : view?.effort,
              projectAgent, root_id: root, projectNodeId: node, projectSessionAvailable: !!view?.session_status, projectCompact: w.awaiting ? view?.session_status?.compact : undefined }}
            status={canSend ? "connected" : "disconnected"}
            editDraftRequest={edit}
            inputHistory={w.history.filter(msg => msg.kind !== "delivery").map(msg => msg.body).filter(body => body.trim())}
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
