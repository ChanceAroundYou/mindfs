import React from "react";
import type { QueuedMessageInfo } from "./actionTypes";
import { renderToolIcon } from "../stream/toolCallIcons";
import { useI18n } from "../../i18n";
import { useQueuedMessagesList, type QueuedMessagesListProps } from "./useQueuedMessagesList";

export async function confirmQueuedSend(queueId: string, confirm: () => Promise<boolean>, send: (id: string) => unknown): Promise<void> {
  if (await confirm()) await send(queueId);
}

function QueueHint({ item, unavailable, sessionAgent }: {
  item: QueuedMessageInfo;
  unavailable: boolean;
  sessionAgent?: string;
}) {
  const { t } = useI18n();
  const id = React.useId();
  const popover = React.useRef<HTMLDivElement>(null);
  const state = item.steer_state;
  if (!state && !unavailable) return null;
  const agy = /^(agy|antigravity)$/i.test(item.agent || sessionAgent || "");
  const message = state ? t(({
    sending: item.steer_mode === "tool_batch" ? "action.queueSteerBatchWaiting" : "action.queueSteerSending",
    sent: "action.queueSteerSent",
    unknown: "action.queueSteerUnknown",
    record_failed: "action.queueSteerRecordFailed",
    rejected: "action.queueSteerRejected",
  } as const)[state]) : t(agy ? "action.queueSteerAgyUnavailable" : "action.queueSteerUnavailable");
  const warning = state === "unknown" || state === "record_failed" || state === "rejected";
  return (
    <>
      <button type="button" data-testid="queued-message-hint" aria-label={message} title={message}
        popoverTarget={id}
        onClick={(event) => {
          const panel = popover.current;
          if (!panel) return;
          const rect = event.currentTarget.getBoundingClientRect();
          panel.style.left = `clamp(8px, ${rect.right - 268}px, 100vw - 288px)`;
          const above = rect.top > window.innerHeight / 2;
          panel.style.top = above ? "auto" : rect.bottom + 4 + "px";
          panel.style.bottom = above ? window.innerHeight - rect.top + 4 + "px" : "auto";
        }}
        style={{ display: "grid", placeItems: "center", width: 28, height: 28, padding: 0, border: 0,
          background: "transparent", cursor: "pointer", color: warning ? "var(--status-warn)" : "var(--text-secondary)" }}>
        <svg width="15" height="15" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" aria-hidden="true">
          <circle cx="10" cy="10" r="8" />
          <path d="M10 5.8v5" strokeLinecap="round" />
          <circle cx="10" cy="14" r="1" fill="currentColor" stroke="none" />
        </svg>
      </button>
      <div ref={popover} id={id} popover="auto" role="status"
        style={{ position: "fixed", inset: "auto", margin: 0, width: "min(280px, 100vw - 16px)",
          maxHeight: "calc(50dvh - 10px)", overflowY: "auto",
          boxSizing: "border-box", padding: "8px 12px", background: "var(--menu-solid-bg, var(--menu-bg))",
          border: "1px solid var(--border-color)", borderRadius: 8, boxShadow: "0 4px 16px #0002",
          color: "var(--text-color)", fontSize: 12, lineHeight: 1.55, whiteSpace: "normal" }}>
        {message}
      </div>
    </>
  );
}

/** 编辑态是本组件私有的：向父层只暴露保存/取消/删除/立即发送四个动作。 */
export function QueuedMessagesList(props: QueuedMessagesListProps) {
  const { queuedMessages, accentColorRaw, isMobile, onRemove, onSendNow, onSteer } = props;
  const { t } = useI18n();
  const unavailable = !queuedMessages.some(item => item.steer_token);
  const hasSending = queuedMessages.some(item => item.steer_state === "sending");
  const {
    askToSend,
    editingQueueId,
    editingQueueText,
    setEditingQueueText,
    startEdit,
    saveEdit,
    cancelEdit,
  } = useQueuedMessagesList(props);

  return (
    <div
      style={{
        display: "flex",
        flexDirection: "column",
        gap: "3px",
        // 移动端曾内缩 31px 给 ActionBar 里的侧栏切换按钮让位。那些按钮已搬进
        // 各视图的 ViewHeader，这里再内缩就只是让队列比输入框窄 31px —— 对齐输入框。
        // 排队卡底与输入框顶的间隙：28px 按钮整颗露出需要 ≥8px（按钮半高 14px
        // 让出 + 视觉间隙），4px 时 ✎ 下沿掉进输入条上沿被埋。maxHeight 分支不动。
        padding: "0 0 8px",
        maxHeight: isMobile ? "116px" : "144px",
        overflowY: "auto",
        scrollbarWidth: "none",
      }}
    >
      {queuedMessages.map((item, index) => (
        <div
          key={item.id}
          data-testid="queued-message-row"
          style={{
            position: "relative",
            display: "grid",
            gridTemplateColumns: isMobile ? "minmax(0, 1fr)" : "minmax(0, 1fr) auto",
            alignItems: isMobile ? "stretch" : "center",
            gap: isMobile ? "2px" : "6px",
            minHeight: "28px",
            flex: "0 0 auto",
            padding: "2px 3px 2px 9px",
            border: `1px solid color-mix(in srgb, ${accentColorRaw} 32%, transparent)`,
            borderRadius: "8px",
            background: "var(--panel-bg)",
            boxShadow: isMobile ? "none" : "var(--panel-shadow)",
          }}
        >
          {editingQueueId === item.id ? (
            <input
              value={editingQueueText}
              onChange={(event) => setEditingQueueText(event.currentTarget.value)}
              onCompositionStart={(event) => { event.currentTarget.dataset.composing = "true"; }}
              onCompositionEnd={(event) => { delete event.currentTarget.dataset.composing; }}
              onKeyDown={(event) => {
                if (event.key === "Enter") {
                  event.preventDefault();
                  if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229 || event.currentTarget.dataset.composing === "true") return;
                  void saveEdit();
                } else if (event.key === "Escape") {
                  event.preventDefault();
                  cancelEdit();
                }
              }}
              autoFocus
              style={{
                minWidth: 0,
                height: "24px",
                border: "none",
                borderRadius: 0,
                background: "transparent",
                color: "var(--text-primary)",
                fontSize: "12px",
                padding: 0,
                outline: "none",
              }}
            />
          ) : (
            <div
              data-testid="queued-message-content"
              title={item.content}
              style={{
                minWidth: 0,
                overflow: isMobile || ["sent", "unknown", "record_failed"].includes(item.steer_state || "") ? "visible" : "hidden",
                textOverflow: "ellipsis",
                whiteSpace: isMobile || ["sent", "unknown", "record_failed"].includes(item.steer_state || "") ? "pre-wrap" : "nowrap",
                overflowWrap: isMobile || ["sent", "unknown", "record_failed"].includes(item.steer_state || "") ? "anywhere" : undefined,
                fontSize: "12px",
                color: "var(--text-secondary)",
                lineHeight: 1.35,
              }}
            >
              {item.content}
            </div>
          )}
          <div
            data-testid="queued-message-actions"
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: isMobile ? "flex-end" : undefined,
              gap: "3px",
            }}
          >
            {editingQueueId === item.id ? (
              <>
                <button
                  type="button"
                  data-testid="queued-message-save"
                  aria-label={t("action.queueSave")}
                  title={t("common.save")}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => void saveEdit()}
                  disabled={!editingQueueText.trim()}
                  style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: editingQueueText.trim() ? accentColorRaw : "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: editingQueueText.trim() ? "pointer" : "not-allowed", opacity: editingQueueText.trim() ? 1 : 0.45 }}
                >
                  <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M20 6 9 17l-5-5" />
                  </svg>
                </button>
                <button
                  type="button"
                  aria-label={t("action.queueCancelEdit")}
                  title={t("common.cancel")}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={cancelEdit}
                  style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                >
                  <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M18 6 6 18" />
                    <path d="m6 6 12 12" />
                  </svg>
                </button>
              </>
            ) : (
              <>
                <QueueHint item={item} unavailable={index === 0 && unavailable} sessionAgent={props.sessionAgent} />
                {item.steer_token && !item.steer_state ? (
                  <button data-testid="queued-message-steer" type="button" disabled={hasSending}
                    title={t(item.steer_mode === "tool_batch" ? "action.queueSteerToolEnd" : "action.queueSteer")}
                    aria-label={t(item.steer_mode === "tool_batch" ? "action.queueSteerToolEnd" : "action.queueSteer")}
                    onClick={() => void onSteer(item.id, item.steer_token!)}
                    style={{ width: 28, height: 28, padding: 0, border: 0, borderRadius: 7, background: "transparent", color: accentColorRaw,
                      display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: hasSending ? "not-allowed" : "pointer", opacity: hasSending ? 0.45 : 1 }}>
                    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                      <path d="M4 5h10a4 4 0 0 1 4 4v2M14 8l4 4 4-4M4 11h6M4 16h8" />
                    </svg>
                  </button>
                ) : null}
                <button
                  type="button"
                  disabled={item.steer_state === "sending"}
                  aria-label={t("action.queueDelete")}
                  title={t("common.delete")}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => void onRemove(item.id)}
                  style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "#dc2626", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                >
                  <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <polyline points="3 6 5 6 21 6" />
                    <path d="M19 6l-1 14H6L5 6" />
                    <path d="M10 11v6" />
                    <path d="M14 11v6" />
                    <path d="M9 6V4h6v2" />
                  </svg>
                </button>
                <button
                  type="button"
                  disabled={!!item.steer_state && item.steer_state !== "rejected"}
                  aria-label={t("action.queueEdit")}
                  title={t("common.edit")}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => startEdit(item)}
                  style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                >
                  <span style={{ display: "inline-flex", transform: "scale(1.125)" }}>
                    {renderToolIcon("edit")}
                  </span>
                </button>
                <button
                  type="button"
                  disabled={hasSending || (!!item.steer_state && item.steer_state !== "rejected")}
                  aria-label={t("action.queueSendNow")}
                  title={t("action.queueSendNow")}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => confirmQueuedSend(item.id, () => askToSend(item.id, t("action.queueSendNowConfirm")), onSendNow)}
                  style={{ width: "28px", height: "28px", border: "none", borderRadius: "7px", background: "transparent", color: "var(--text-secondary)", display: "inline-flex", alignItems: "center", justifyContent: "center", cursor: "pointer" }}
                >
                  <svg xmlns="http://www.w3.org/2000/svg" width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
                    <path d="M0 0h24v24H0z" fill="none" />
                    <g fill="currentColor" fillRule="evenodd" clipRule="evenodd">
                      <path d="M3 14a1 1 0 0 1 1-1h12a3 3 0 0 0 3-3V6a1 1 0 1 1 2 0v4a5 5 0 0 1-5 5H4a1 1 0 0 1-1-1" />
                      <path d="M3.293 14.707a1 1 0 0 1 0-1.414l4-4a1 1 0 0 1 1.414 1.414L5.414 14l3.293 3.293a1 1 0 1 1-1.414 1.414z" />
                    </g>
                  </svg>
                </button>
              </>
            )}
          </div>
        </div>
      ))}
    </div>
  );
}
