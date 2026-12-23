import React, { useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { usePendingAsks } from "../../app/PendingAsksContext";
import { AskCard } from "./AskCard";

import { Button } from "../common/Button";
import type { PendingAskNodeItem } from "../../shared/pendingAskTypes";

function useAnchor(open: boolean) {
  const anchor = React.useRef<HTMLButtonElement>(null);
  const [position, setPosition] = useState<React.CSSProperties>({});
  React.useLayoutEffect(() => {
    if (!open) return;
    const update = () => {
      const box = anchor.current?.getBoundingClientRect();
      if (!box) return;
      const width = Math.min(460, innerWidth - 24);
      const above = box.top >= innerHeight - box.bottom;
      const gap = (above ? innerHeight - box.top : box.bottom) + 8;
      setPosition({ width, left: Math.max(12, Math.min(box.right - width, innerWidth - width - 12)),
        [above ? "bottom" : "top"]: gap, maxHeight: Math.min(680, innerHeight - gap - 12) });
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [open]);
  return { anchor, position };
}

function Source({ ask, close }: { ask: PendingAskNodeItem; close: () => void }) {
  const { t } = useI18n();
  const { projectName, openTask } = usePendingAsks();
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const root = ask.root_id || "";
  const view = async () => {
    setLoading(true);
    setFailed(false);
    try {
      if (await openTask(ask)) close();
      else setFailed(true);
    } catch {
      setFailed(true);
    } finally {
      setLoading(false);
    }
  };
  return <div style={{ borderBottom: "1px solid var(--border-color)", paddingBottom: 10 }}>
    <div style={{ display: "flex", flexWrap: "wrap", gap: "4px 16px", fontSize: 12, color: "var(--text-secondary)" }}>
      <span>{t("task.pendingAsk.device")} · {ask._nodeName || ask._nodeId || t("task.pendingAsk.local")}</span>
      {root && <span>{t("task.pendingAsk.project")} · {projectName(root, ask._nodeId) || root}</span>}
    </div>
    <div style={{ display: "flex", alignItems: "center", gap: 10, marginTop: 8 }}>
      <strong style={{ flex: 1, fontSize: 14 }}>{ask.task_id
        ? [t("task.pendingAsk.task"), ask.task_number ? `#${ask.task_number}` : ask.task_id, ask.task_name].join(" ")
        : t("task.pendingAsk.noTask")}</strong>
      {ask.task_id && <Button type="button" disabled={loading} onClick={view} data-testid="approval-open-task">
        {t("task.pendingAsk.viewTask")}
      </Button>}
    </div>
    {failed && <div role="alert">{t("task.pendingAsk.openFailed")}</div>}
  </div>;
}

export function GlobalPendingAskCenter() {
  const { t } = useI18n();
  const { asks, answeringId, answerAsk } = usePendingAsks();
  const [open, setOpen] = useState(false);
  const { anchor, position } = useAnchor(open);
  const close = () => { setOpen(false); anchor.current?.focus(); };
  React.useEffect(() => { if (!asks.length) setOpen(false); }, [asks.length]);
  if (!asks.length) return null;
  return <div data-testid="global-pending-asks" style={rootStyle}>
    <button ref={anchor} type="button" data-testid="global-pending-asks-toggle" aria-expanded={open}
      aria-label={t("task.pendingAsk.globalOpen")} onClick={() => setOpen(!open)} style={toggleStyle}>
      {t("task.pendingAsk.globalButton", { count: asks.length })}
    </button>
    {open && createPortal(<section role="dialog" aria-label={t("task.pendingAsk.globalTitle")}
      onKeyDown={e => { if (e.key === "Escape") { e.stopPropagation(); close(); } }}
      data-testid="global-pending-asks-panel" style={{ ...panelStyle, ...position }}>
      <header style={headerStyle}>
        <strong>{t("task.pendingAsk.globalTitle")} · {asks.length}</strong>
        <Button type="button" data-testid="global-pending-asks-close" onClick={close} icon="×">{t("task.pendingAsk.close")}</Button>
      </header>
      <div style={{ overflowY: "auto", overscrollBehavior: "contain", padding: 12 }}>
        {asks.map(ask => <article key={`${ask._nodeId}:${ask.root_id}:${ask.id}`} data-ask-id={ask.id}
          data-testid="global-pending-ask" style={itemStyle}>
          <Source ask={ask} close={close} />
          <AskCard embedded ask={ask} busy={!!answeringId} testIdPrefix="global-pending-ask"
            onAnswer={input => answerAsk(ask, input)} />
        </article>)}
      </div>
    </section>, document.body)}
  </div>;
}

const rootStyle: React.CSSProperties = {
  marginLeft: "auto",
  flexShrink: 0,
};

const toggleStyle: React.CSSProperties = {
  fontSize: 12,
  padding: "2px 8px", height: 24, whiteSpace: "nowrap",
  borderRadius: 999,
  border: "1px solid var(--border-color)",
  background: "var(--bg-elevated, var(--bg-primary))",
  color: "var(--text-primary)",
  boxShadow: "0 4px 14px rgba(0,0,0,0.18)",
  cursor: "pointer",
};
const panelStyle: React.CSSProperties = {
  position: "fixed", zIndex: 1500, boxSizing: "border-box", display: "flex", flexDirection: "column",
  borderRadius: 16, overflow: "hidden", background: "var(--bg-secondary, Canvas)", color: "var(--text-primary)",
  border: "1px solid var(--border-color)", boxShadow: "0 12px 42px rgba(0,0,0,.2)",
};
const headerStyle: React.CSSProperties = {
  display: "flex", justifyContent: "space-between", alignItems: "center", padding: "12px 16px",
  background: "var(--bg-primary, Canvas)", borderBottom: "1px solid var(--border-color)", fontSize: 16,
};
const itemStyle: React.CSSProperties = {
  background: "var(--bg-primary, Canvas)", border: "1px solid var(--border-color)", borderRadius: 12,
  padding: 14, marginBottom: 10, overflowWrap: "anywhere", lineHeight: 1.55,
};
