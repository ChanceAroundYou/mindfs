import { createPortal } from "react-dom";
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useI18n } from "../../i18n";
import type { KanbanTask } from "../../shared/taskTypes";
import { MarkdownViewer } from "../common/MarkdownViewer";
import { useProjectWorkspace } from "./useProjectWorkspace";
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
  if (!props.node) return <>{props.children}</>;
  return <NodeWorkspace key={JSON.stringify([props.node, props.root])} {...props} />;
}

function NodeWorkspace({ root, node, mobile, children }: WorkspaceProps) {
  const { t } = useI18n();
  const [mode, setMode] = useState<"board" | "split" | "chat">("board");
  const visible = mode !== "board";
  const w = useProjectWorkspace(root, node, visible);
  const showBoard = mode === "board" || (!mobile && mode === "split");
  const workspace = useRef<HTMLDivElement>(null);
  const [controlsTarget, setControlsTarget] = useState<Element | null>(null);
  useLayoutEffect(() => {
    setControlsTarget(workspace.current?.closest("[data-project-workspace-root]")?.querySelector("[data-project-workspace-controls]") ?? null);
  }, []);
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
  const { view } = w;
  const canSend = Boolean(view) && !view?.revoked && !view?.link_conflict && !w.busy && w.error !== "load";
  const hasPlan = Boolean(view && (view.goal?.trim() || view.stage?.trim() || view.roadmap?.trim()));
  const controls = (<div className="pr-tabs">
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
      </div>);
  return (
    <div className="pr-workspace" ref={workspace}>
      {controlsTarget ? createPortal(controls, controlsTarget) : controls}
      <div className="pr-panes">
        <aside hidden={!visible} className="pr-panel" style={{ flexBasis: showBoard ? w.width + "%" : "100%" }}>
          {(view?.revoked || view?.revocable || hasPlan || view?.link_conflict || w.error) && (
            <div className="pr-head">
              <div className="pr-top">
                {view?.revoked && <span className="pr-state">{t("pr.paused")}</span>}
                {view?.revoked && (
                  <button disabled={w.busy} onClick={() => void w.apply({ action: "issue_read" })}>
                    {t("pr.resume")}
                  </button>
                )}
                {view?.revocable && (
                  <details className="pr-menu">
                    <summary aria-label={t("pr.options")}>⋯</summary>
                    <button disabled={w.busy} onClick={() => void w.apply({ action: "revoke_read" })}>
                      {t("pr.pause")}
                    </button>
                  </details>
                )}
              </div>
              {hasPlan && view && (
                <details className="pr-plan">
                  <summary>{t("pr.plan")}</summary>
                  {view.goal && <p>{view.goal}</p>}
                  {view.stage && <p>{view.stage}</p>}
                  {view.roadmap && <MarkdownViewer content={view.roadmap} root={root} />}
                </details>
              )}
              {view?.link_conflict && <p role="alert">{t("pr.linkConflict")}</p>}
              {w.error && <p role="alert">{t(w.error === "write" ? "pr.failed" : "pr.loadError")}</p>}
            </div>
          )}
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
              <button disabled={w.busy} onClick={() => {
                const el = history.current;
                if (el) anchor.current = el.scrollHeight - el.scrollTop;
                void w.refresh(w.history[0]?.seq);
              }}>{t("pr.older")}</button>
            )}
            {!view?.link_conflict && !w.history.length && <div className="pr-empty">{t("pr.empty")}</div>}
            {w.history.map((msg) => (
              <article key={msg.id}>
                <div className="pr-bubble">{msg.body}</div>
                <div className="pr-meta">
                  {msg.at && new Date(msg.at).toLocaleString() + " · "}
                  {t(`pr.msg.${msg.state}` as any)}
                </div>
                {msg.answer && (
                  <div className="pr-answer">
                    <MarkdownViewer content={msg.answer} root={root} />
                  </div>
                )}
              </article>
            ))}
          </div>
          <form className="pr-compose" onSubmit={(e) => { e.preventDefault(); w.send(); }}>
            <textarea
              aria-label={t("pr.chat")}
              value={w.draft}
              rows={2}
              placeholder={t("pr.placeholder")}
              disabled={w.busy}
              onChange={(e) => w.setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (!e.nativeEvent.isComposing && !e.shiftKey && (!mobile || e.metaKey || e.ctrlKey) && e.key === "Enter" && canSend) {
                  e.preventDefault();
                  w.send();
                }
              }}
            />
            <div className="pr-row">
              <small>{w.pending ? t("pr.pending") : !mobile && t("pr.hint")}</small>
              <button type="submit" className="pr-primary" disabled={!canSend || !w.draft.trim()}>{t("pr.send")}</button>
            </div>
          </form>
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
