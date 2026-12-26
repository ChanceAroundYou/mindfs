import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useI18n } from "../../i18n";
import { isSelfNode } from "../../shared/selfNodeStore";
import type { KanbanTask } from "../../shared/taskTypes";
import { projectCounts, useProjectWorkspace } from "./useProjectWorkspace";
import "./projectWorkspace.css";

type WorkspaceProps = {
  root: string;
  node: string;
  name: string;
  tasks: KanbanTask[];
  mobile: boolean;
  select: (task: KanbanTask) => void;
  children: ReactNode;
};

export function ProjectWorkspace(props: WorkspaceProps) {
  if (!isSelfNode(props.node)) return <>{props.children}</>;
  return <LocalWorkspace key={JSON.stringify([props.node, props.root])} {...props} />;
}

function LocalWorkspace({ root, node, name, tasks, mobile, select, children }: WorkspaceProps) {
  const { t } = useI18n();
  const [mode, setMode] = useState<"board" | "split" | "chat">("board");
  const visible = mode !== "board";
  const w = useProjectWorkspace(root, node, visible);
  const showBoard = mode === "board" || (!mobile && mode === "split");
  const counts = projectCounts(root, tasks);
  const pilot = tasks.find((x) => x.root_id === root && x.id === w.view?.pilot_task);
  const history = useRef<HTMLDivElement>(null);
  const pinned = useRef(true);
  const anchor = useRef(0);
  useLayoutEffect(() => {
    const el = history.current;
    if (!el || !visible) return;
    if (anchor.current) {
      el.scrollTop = el.scrollHeight - anchor.current;
      anchor.current = 0;
    } else if (pinned.current) el.scrollTop = el.scrollHeight;
  }, [w.history, visible]);
  const { view, plan } = w;
  const disabled = w.busy || w.error === "load";
  const canSend = view?.ready && view.active && !disabled;
  const state =
    view && ["unauthorized", "running", "backoff", "unavailable", "stale", "idle", "disabled"].includes(view.state)
      ? view.state
      : "idle";
  return (
    <div className="pr-workspace">
      <div className="pr-tabs">
        <strong title={name}>{name}</strong>
        <div role="group" aria-label={t("pr.display")}>
          <button aria-pressed={mode === "board"} onClick={() => setMode("board")}>
            {t("pr.board")}
          </button>
          {!mobile && (
            <button aria-pressed={mode === "split"} onClick={() => setMode("split")}>
              {t("pr.split")}
            </button>
          )}
          <button aria-pressed={mode === "chat" || (mobile && visible)} onClick={() => setMode("chat")}>
            {t("pr.chat")}
          </button>
        </div>
      </div>
      <div className="pr-panes">
        <aside hidden={!visible} className="pr-panel" style={{ flexBasis: showBoard ? w.width + "%" : "100%" }}>
          <div className="pr-head">
            <div className="pr-top">
              <strong>Project Router</strong>
              {view && (
                <span className="pr-state" data-live={view.active && view.ready}>
                  {t(`pr.state.${state}` as any)}
                </span>
              )}
              <button
                className="pr-refresh"
                title={t("task.refresh")}
                disabled={w.busy}
                onClick={() => void w.refresh()}
              >
                ↻
              </button>
            </div>
            <div className="pr-stats">
              <span>{t("pr.done", { done: counts.done, total: counts.total })}</span>
              <span>{t("pr.running", { count: counts.running })}</span>
              <span>{t("pr.waiting", { count: counts.waiting })}</span>
            </div>
            <progress value={counts.done} max={counts.total || 1} aria-label={t("pr.progress")} />
            {view?.enabled && (
              <>
                <details className="pr-plan" open={plan ? true : undefined}>
                  <summary>
                    {view.stage || t("pr.plan")} · {view.goal || t("pr.addGoal")}
                  </summary>
                  {plan ? (
                    <div className="pr-form">
                      {(["goal", "stage", "roadmap"] as const).map((k) => (
                        <label key={k}>
                          {t(`pr.${k}` as any)}
                          <textarea
                            rows={k === "roadmap" ? 4 : 1}
                            value={plan[k]}
                            onChange={(e) => w.setPlan({ ...plan, [k]: e.target.value })}
                          />
                        </label>
                      ))}
                      <div className="pr-row">
                        <button
                          disabled={disabled || view.token !== plan.token}
                          className="pr-primary"
                          onClick={w.save}
                        >
                          {t("pr.save")}
                        </button>
                        <button disabled={w.busy} onClick={() => w.setPlan(undefined)}>
                          {t("pr.cancel")}
                        </button>
                      </div>
                      {view.token !== plan.token && <small role="alert">{t("pr.conflict")}</small>}
                    </div>
                  ) : (
                    <>
                      <p>{view.goal}</p>
                      <ol>
                        {view.roadmap
                          .split("\n")
                          .filter(Boolean)
                          .map((s, i) => (
                            <li key={i}>{s}</li>
                          ))}
                      </ol>
                      <button
                        onClick={() =>
                          w.setPlan({ goal: view.goal, stage: view.stage, roadmap: view.roadmap, token: view.token })
                        }
                      >
                        {t("pr.edit")}
                      </button>
                    </>
                  )}
                </details>
                <details>
                  <summary>
                    {t("pr.routing")} · {t(view.use_router ? "pr.defaultOn" : "pr.defaultOff")}
                  </summary>
                  <p>
                    {view.model} · {t("pr.policy")}
                  </p>
                  <div className="pr-row">
                    <button
                      disabled={disabled || (!view.use_router && !canSend)}
                      onClick={() =>
                        void w.apply(
                          { action: "default", use_router: !view.use_router },
                          t(view.use_router ? "pr.confirmOff" : "pr.confirmOn"),
                        )
                      }
                    >
                      {t(view.use_router ? "pr.switchOff" : "pr.switchOn")}
                    </button>
                    {view.revocable && (
                      <button
                        disabled={disabled}
                        onClick={() =>
                          void w.apply(
                            { action: "revoke_read" },
                            t("task.pilotConfirmRead", { action: t("task.pilotAction.revoke_read") }),
                          )
                        }
                      >
                        {t("task.pilotAction.revoke_read")}
                      </button>
                    )}
                  </div>
                </details>
                {view.occupied && (
                  <div className="pr-row">
                    <small>{t("pr.occupied")}</small>
                    {pilot && (
                      <button onClick={() => select(pilot)}>
                        #{pilot.task_number} {pilot.name || t("pr.task")}
                      </button>
                    )}
                  </div>
                )}
                {!view.active && view.ready && (
                  <button
                    className="pr-primary"
                    disabled={disabled}
                    onClick={() =>
                      void w.apply(
                        { action: "issue_read" },
                        t("task.pilotConfirmRead", { action: t("task.pilotAction.issue_read") }),
                      )
                    }
                  >
                    {t("task.pilotAction.issue_read")}
                  </button>
                )}
                {!view.ready && <p>{t("task.pilotNotReady")}</p>}
              </>
            )}
            {w.error && <p role="alert">{t(w.error === "write" ? "pr.failed" : "pr.loadError")}</p>}
          </div>
          {view && !view.enabled && (
            <div className="pr-empty">
              <strong>{t("pr.start")}</strong>
              <p>{t("pr.intro")}</p>
              <button
                className="pr-primary"
                disabled={disabled}
                onClick={() => void w.apply({ action: "initialize" }, t("pr.confirmInit"))}
              >
                {t("pr.enable")}
              </button>
            </div>
          )}
          {view?.enabled && (
            <>
              <div
                ref={history}
                className="pr-history"
                role="log"
                aria-label={t("pr.chat")}
                onScroll={(e) => {
                  const el = e.currentTarget;
                  pinned.current = el.scrollHeight - el.scrollTop - el.clientHeight < 55;
                }}
              >
                {w.more && (
                  <button
                    disabled={w.busy}
                    onClick={() => {
                      const el = history.current;
                      if (el) anchor.current = el.scrollHeight - el.scrollTop;
                      void w.refresh(w.history[0]?.seq);
                    }}
                  >
                    {t("pr.older")}
                  </button>
                )}
                {!w.history.length && <div className="pr-empty">{t("pr.empty")}</div>}
                {w.history.map((msg) => (
                  <article key={msg.id}>
                    <div className="pr-bubble">{msg.body}</div>
                    <div className="pr-meta">
                      {msg.at && new Date(msg.at).toLocaleString() + " · "}
                      {t(`pr.msg.${msg.state}` as any)}
                    </div>
                    {msg.answer && (
                      <div className="pr-answer">
                        <strong>Project Router</strong>
                        <p>{msg.answer}</p>
                      </div>
                    )}
                  </article>
                ))}
              </div>
              <form
                className="pr-compose"
                onSubmit={(e) => {
                  e.preventDefault();
                  w.send();
                }}
              >
                <textarea
                  aria-label={t("pr.chat")}
                  value={w.draft}
                  rows={2}
                  placeholder={t("pr.placeholder")}
                  disabled={w.busy}
                  onChange={(e) => w.setDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (!e.nativeEvent.isComposing && (e.metaKey || e.ctrlKey) && e.key === "Enter" && canSend)
                      w.send();
                  }}
                />
                <div className="pr-row">
                  <small>{t(w.pending ? "pr.pending" : "pr.hint")}</small>
                  <button type="submit" className="pr-primary" disabled={!canSend || !w.draft.trim()}>
                    {t("pr.send")}
                  </button>
                </div>
              </form>
            </>
          )}
        </aside>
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
