import { createPortal } from "react-dom";
import { useContext, useMemo, useState, type ReactNode } from "react";
import { ProjectWorkspaceHeader } from "../../layout/ProjectWorkspaceHeader";
import { fileMenuItemStyle } from "../file/FileOperations";
import { useI18n } from "../../i18n";
import { SessionViewer } from "../session/SessionViewer";
import { ActionBar } from "../action/ActionBar";
import { MarkdownViewer } from "../common/MarkdownViewer";
import { useProjectWorkspace } from "./useProjectWorkspace";
import "./projectWorkspace.css";

type WorkspaceProps = {
  root: string;
  node: string;
  name: string;
  mobile: boolean;
  children: ReactNode;
};

export function ProjectWorkspace(props: WorkspaceProps) {
  if (!props.node) return <>{props.children}</>;
  return <NodeWorkspace key={JSON.stringify([props.node, props.root])} {...props} />;
}

function NodeWorkspace({ root, node, name, mobile, children }: WorkspaceProps) {
  const { t } = useI18n();
  // Mount the editor on first open, then keep its selection and draft across view switches.
  const [selected, setSelected] = useState<"board" | "split" | "chat">();
  const mode = selected ?? "board";
  const visible = mode !== "board";
  const w = useProjectWorkspace(root, node, visible);
  const showBoard = mode === "board" || (!mobile && mode === "split");
  const header = useContext(ProjectWorkspaceHeader);
  const [edit, setEdit] = useState<{ id: number; content: string } | null>(null);
  const { view } = w;
  const unverified = w.history.some(msg => msg.state === "unverified");
  const key = JSON.stringify(["project", node, root]);
  const [agent, ...model] = (view?.model || "router").split(" ");
  const options = useMemo(() => (view?.agents ?? []).map(a => ({
    name: a.name, installed: true, available: true, models: a.models ?? [],
  })), [view?.agents]);
  const projectAgent = options.length ? {
    options,
    disabled: w.busy || w.pending || w.error === "load",
    select: (next: string, id = "") => {
      if (!w.pending && !w.busy) void w.apply({ action: "select_agent", agent: next, model: id });
    },
  } : undefined;
  const exchanges = useMemo(() => w.history.flatMap(msg => {
    // Reserve a stable sequence for a reply even when it arrives after the next question.
    const user = { seq: msg.seq * 2, role: "user", content: msg.body, timestamp: msg.at };
    return msg.answer
      ? [user, { seq: user.seq + 1, role: "assistant", content: msg.answer, timestamp: msg.answered_at }]
      : [user];
  }), [w.history]);
  const session = { key, name, agent, model: model.join(" "), _nodeId: node, exchanges, pending: w.pending };
  const canSend = Boolean(view) && !view?.revoked && !w.busy && w.error !== "load";
  const hasPlan = Boolean(view && (view.goal?.trim() || view.stage?.trim() || view.roadmap?.trim()));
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
      {header?.controls ? createPortal(controls, header.controls) : !header && controls}
      {visible && view?.revocable && header?.menu && createPortal(
        <button
          type="button"
          style={fileMenuItemStyle}
          disabled={w.busy || w.error === "load"}
          onKeyDown={(event) => { if (event.key === "Escape") header.closeMenu(); }}
          onClick={() => {
            header.closeMenu();
            void w.apply({ action: "revoke_read" });
          }}
        >
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
            <circle cx="12" cy="12" r="9" />
            <path d="M9.5 8v8m5-8v8" />
          </svg>
          {t("pr.pause")}
        </button>,
        header.menu,
      )}
      <div className="pr-panes">
        {selected && <aside hidden={!visible} className="pr-panel" style={{ flexBasis: showBoard ? w.width + "%" : "100%" }}>
          {(view?.revoked || hasPlan || unverified || w.error) && (
            <div className="pr-head">
              {view?.revoked && (
                <div className="pr-state">
                  <span>{t("pr.paused")}</span>
                  <button type="button" disabled={w.busy || w.error === "load"} onClick={() => void w.apply({ action: "issue_read" })}>
                    {t("pr.resume")}
                  </button>
                </div>
              )}
              {hasPlan && view && (
                <details className="pr-plan">
                  <summary>{t("pr.plan")}</summary>
                  {view.goal && <p>{view.goal}</p>}
                  {view.stage && <p>{view.stage}</p>}
                  {view.roadmap && <MarkdownViewer content={view.roadmap} root={root} />}
                </details>
              )}
              {unverified && <p role="alert">{t("pr.msg.unverified")}</p>}
              {w.error && <p role="alert">
                {t(w.error === "write" ? "pr.failed" : w.denied ? `pr.${w.denied}` : "pr.loadError")}
                {w.error === "load" && <button onClick={() => void w.refresh()}>{t("common.retry")}</button>}
              </p>}
            </div>
          )}
          <SessionViewer
            interactionMode="drawer"
            rootId={root}
            session={session}
            loading={!view && !w.error}
            agents={options}
            externalHistory={{
              status: view?.session_status,
              before: w.more ? (
                <button className="pr-older" disabled={w.busy} onClick={() => void w.refresh(w.history[0]?.seq)}>
                  {t("pr.older")}
                </button>
              ) : null,
            }}
            onEditUserMessage={(content) => setEdit(prev => ({ id: (prev?.id ?? 0) + 1, content }))}
          />
          <ActionBar
            currentRootId={root}
            currentSession={{ key, session_key: view?.session_key, pending: w.pending, name, type: "chat", agent, model: session.model, projectAgent, root_id: root, projectNodeId: node }}
            status={canSend ? "connected" : "disconnected"}
            editDraftRequest={edit}
            inputHistory={w.history.map(msg => msg.body)}
            mobileEnterKeySends={w.mobileEnterKeySends}
            sendShortcut={w.sendShortcut}
            onSendMessage={w.send}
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
