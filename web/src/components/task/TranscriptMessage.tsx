import React from "react";
import { useI18n } from "../../i18n/index";
import type { TranscriptTurn } from "../../shared/taskMessages";
import { formatTime } from "../session/sessionViewerFormat";
import type { Locale } from "../../i18n/types";

/**
 * 任务对话流的一条转录消息：用户留言靠右，Router 回复靠左。
 *
 * 取代已退役的 ActivityMessage —— 提问/审批不再长在消息流里（统一走
 * TaskPendingAskCard），这里只剩「谁说了什么」：user / assistant 两种角色，
 * system/internal 角色在 visibleTranscriptTurns 里已被滤掉，不会到达这里。
 */
export type TranscriptMessageProps = {
  turn: TranscriptTurn;
  locale: Locale;
};

export function TranscriptMessage({ turn, locale }: TranscriptMessageProps): React.ReactElement {
  const { t } = useI18n();
  const timeLabel = turn.timestamp ? formatTime(turn.timestamp, locale) : "";

  if (turn.kind === "user") {
    return (
      <div data-testid="transcript-message-user" style={userRowStyle}>
        <div style={userBubbleStyle}>{turn.text}</div>
        {timeLabel ? <div style={metaTimeStyle}>{timeLabel}</div> : null}
      </div>
    );
  }

  return (
    <div data-testid="transcript-message-assistant" style={assistantRowStyle}>
      <div style={assistantHeaderStyle}>
        <span style={assistantNameStyle}>{t("task.conversation.router")}</span>
        {turn.agent ? <span style={metaTextStyle}>{turn.agent}</span> : null}
        {turn.model ? <span style={metaTextStyle}>{turn.model}</span> : null}
        {timeLabel ? <span style={metaTimeStyle}>{timeLabel}</span> : null}
      </div>
      <div style={assistantBodyStyle}>{turn.text}</div>
    </div>
  );
}

const assistantRowStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  width: "100%",
  minWidth: 0,
};

const assistantHeaderStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  flexWrap: "wrap",
  gap: 6,
  fontSize: 11,
  color: "var(--text-secondary)",
};

const assistantNameStyle: React.CSSProperties = {
  fontWeight: 700,
  color: "var(--text-primary)",
};

const metaTextStyle: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
  overflowWrap: "anywhere",
};

const metaTimeStyle: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
  whiteSpace: "nowrap",
};

const assistantBodyStyle: React.CSSProperties = {
  fontSize: 14,
  lineHeight: 1.5,
  color: "var(--text-primary)",
  whiteSpace: "pre-wrap",
  overflowWrap: "anywhere",
  wordBreak: "break-word",
  minWidth: 0,
};

const userRowStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  alignItems: "flex-end",
  gap: 4,
  width: "100%",
};

const userBubbleStyle: React.CSSProperties = {
  padding: "10px 16px",
  borderRadius: "18px 18px 4px 18px",
  background: "rgba(148,163,184,0.14)",
  color: "var(--text-primary)",
  fontSize: 14,
  lineHeight: 1.5,
  whiteSpace: "pre-wrap",
  overflowWrap: "anywhere",
  wordBreak: "break-word",
  maxWidth: "min(80%, 640px)",
  minWidth: 0,
};