import React from "react";
import { useI18n } from "../../i18n/index";
import type { TaskMessage } from "../../shared/taskMessages";
import { formatTime } from "../session/sessionViewerFormat";
import type { Locale } from "../../i18n/types";

/**
 * 排队中的任务留言：显示、取消、「立即执行」。
 *
 * 留言先进 Router 的统一队列（计划 §7.1/§7.3）；任务未启动或 Router 忙时新留言
 * 在这里排队。「立即执行」复用任务控制面的 RunNow，派发最早一条排队留言。
 * 取消只对未消费留言有效，终态由后端拒绝并把错误回传展示。
 */
export type QueuedMessageListProps = {
  messages: TaskMessage[];
  cancellingId: string | null;
  runningNow: boolean;
  error?: string | null;
  locale: Locale;
  onCancel: (message: TaskMessage) => void;
  onRunNow: () => void;
};

export function QueuedMessageList({
  messages,
  cancellingId,
  runningNow,
  error,
  locale,
  onCancel,
  onRunNow,
}: QueuedMessageListProps): React.ReactElement | null {
  const { t } = useI18n();
  if (!messages.length) return null;
  const routing = messages.find((message) => message.project_routing)?.project_routing;
  const hint = routing && {
    handoff_required: t("task.queue.handoff"),
    frozen: t("task.queue.frozen"),
    expired: t("task.queue.expired"),
    unconfirmed: t("task.queue.unconfirmed"),
  }[routing];
  return (
    <div data-testid="task-message-queue" style={queueStyle}>
      <div style={queueHeaderStyle}>
        <span>{t("task.queue.title", { count: messages.length })}</span>
        <button
          type="button"
          data-testid="task-queue-run-now"
          onClick={onRunNow}
          disabled={runningNow}
          style={runNowButtonStyle}
        >
          {runningNow ? t("task.queue.runningNow") : t("task.queue.runNow")}
        </button>
      </div>
      {hint && <div role="status" style={queueBodyStyle}>{hint}</div>}
      {messages.map((message) => (
        <div key={message.id} data-testid="queued-message" style={queueItemStyle}>
          <div style={queueBodyStyle}>{message.body}</div>
          <div style={queueMetaStyle}>
            {message.created_at ? (
              <span>{formatTime(message.created_at, locale)}</span>
            ) : null}
            {message.agent ? <span>{message.agent}</span> : null}
            {message.model ? <span>{message.model}</span> : null}
            <button
              type="button"
              data-testid="queued-message-cancel"
              onClick={() => onCancel(message)}
              disabled={cancellingId === message.id || runningNow}
              style={cancelButtonStyle}
            >
              {cancellingId === message.id ? t("task.queue.cancelling") : t("task.queue.cancel")}
            </button>
          </div>
        </div>
      ))}
      {error ? <div data-testid="task-queue-error" style={queueErrorStyle}>{error}</div> : null}
    </div>
  );
}

const queueStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  border: "1px dashed var(--border-subtle, rgba(148, 163, 184, 0.45))",
  borderRadius: 10,
  padding: 8,
};

const queueHeaderStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  justifyContent: "space-between",
  gap: 8,
  fontSize: 12,
  color: "var(--text-secondary)",
};

const queueItemStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  borderRadius: 8,
  background: "rgba(148,163,184,0.10)",
  padding: "6px 10px",
};

const queueBodyStyle: React.CSSProperties = {
  fontSize: 13,
  color: "var(--text-primary)",
  whiteSpace: "pre-wrap",
  overflowWrap: "anywhere",
  wordBreak: "break-word",
};

const queueMetaStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  flexWrap: "wrap",
  gap: 8,
  fontSize: 11,
  color: "var(--text-secondary)",
};

const runNowButtonStyle: React.CSSProperties = {
  fontSize: 12,
  padding: "2px 10px",
  borderRadius: 999,
  border: "1px solid var(--border-subtle, rgba(148, 163, 184, 0.45))",
  background: "transparent",
  color: "var(--text-primary)",
  cursor: "pointer",
};

const cancelButtonStyle: React.CSSProperties = {
  fontSize: 11,
  padding: "1px 8px",
  borderRadius: 999,
  border: "1px solid var(--border-subtle, rgba(148, 163, 184, 0.45))",
  background: "transparent",
  color: "var(--text-secondary)",
  cursor: "pointer",
};

const queueErrorStyle: React.CSSProperties = {
  fontSize: 12,
  color: "var(--status-bad, #dc2626)",
};