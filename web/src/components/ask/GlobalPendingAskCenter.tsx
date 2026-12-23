import React, { useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { usePendingAsks } from "../../app/PendingAsksContext";
import { AskCard } from "./AskCard";

// 全局待办入口：无任务、无源会话的审批也从这里被发现和回答。
// 固定浮层必须 portal 到 body —— main 的 contain: paint 会给 fixed 建包含块。

export function GlobalPendingAskCenter() {
  const { t } = useI18n();
  const { asks, answeringId, error, answerAsk } = usePendingAsks();
  const [open, setOpen] = useState(false);

  if (!asks.length) return null;

  const content = (
    <div data-testid="global-pending-asks" style={rootStyle}>
      {open && typeof document !== "undefined" ? createPortal(
        <div data-testid="global-pending-asks-panel" style={panelStyle}>
          <div style={headerStyle}>
            <strong>{t("task.pendingAsk.globalTitle")}</strong>
            <button
              type="button"
              data-testid="global-pending-asks-close"
              onClick={() => setOpen(false)}
              style={buttonStyle}
            >
              {t("task.pendingAsk.close")}
            </button>
          </div>
          {error ? (
            <div data-testid="global-pending-asks-error" role="alert" style={errorStyle}>
              {error}
            </div>
          ) : null}
          {asks.map((ask) => {
            const nodeLabel = ask._nodeName || ask._nodeId || "";
            return (
              <div
                key={`${ask._nodeId || ""}:${ask.id}`}
                data-testid="global-pending-ask"
                data-ask-id={ask.id}
                style={itemStyle}
              >
                <AskCard
                  ask={ask}
                  busy={!!answeringId}
                  testIdPrefix="global-pending-ask"
                  meta={[nodeLabel, ask.task_number ? `#${ask.task_number}` : ask.task_id, ask.task_name].filter(Boolean).join(" · ")}
                  onAnswer={(input) => answerAsk(ask, input)}
                />
              </div>
            );
          })}
        </div>, document.body
      ) : null}
      <button
        type="button"
        data-testid="global-pending-asks-toggle"
        aria-label={t("task.pendingAsk.globalOpen")}
        onClick={() => setOpen((prev) => !prev)}
        style={toggleStyle}
      >
        {t("task.pendingAsk.globalButton", { count: asks.length })}
      </button>
    </div>
  );

  return content;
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
  position: "fixed", top: "10dvh", right: 16, zIndex: 1500, boxSizing: "border-box",
  width: "min(420px, calc(100vw - 32px))",
  maxHeight: "min(60vh, 520px)",
  overflowY: "auto",
  padding: 12,
  borderRadius: 10,
  border: "1px solid var(--border-color)",
  background: "var(--bg-elevated, var(--bg-primary))",
  boxShadow: "0 8px 28px rgba(0,0,0,0.24)",
};
const headerStyle: React.CSSProperties = {
  display: "flex",
  justifyContent: "space-between",
  alignItems: "center",
  marginBottom: 8,
  fontSize: 13,
};
const itemStyle: React.CSSProperties = {
  padding: "8px 0",
  borderTop: "1px solid var(--border-color)",
};
const buttonStyle: React.CSSProperties = { fontSize: 12 };
const errorStyle: React.CSSProperties = { fontSize: 12, color: "var(--status-bad, #dc2626)", marginBottom: 6 };
