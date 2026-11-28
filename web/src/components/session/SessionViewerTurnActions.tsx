import React from "react";
import type { ReactNode } from "react";
import type { MessageKey } from "../../i18n/index";
import { ForkIcon } from "./AskUserQuestionCard";
import { SessionViewerActionRow } from "./SessionViewerActionRow";

/**
 * 一轮**已完整结束**的 agent 回复的控件行：复制 / fork / 完成时间。
 *
 * 只放「作用于这一轮」的控件；模型、上下文、缓存命中属于会话的持续状态，放在同一行
 * 右侧的状态条（`SessionViewerStatusBar`），不随每轮重复。agent 身份也在状态条里，
 * 这里不再重复画图标。
 *
 * 行骨架统一由 `SessionViewerActionRow` 提供：历史轮只传左侧控件，最新完成轮额外传
 * `right` 渲染状态条；运行中/子代理运行时本组件整条不渲染，由等待提示占用同一行，
 * 因此等待态与复制/fork 控件互斥。
 */
export type SessionViewerTurnActionsProps = {
  time: string;
  durationLabel: string;
  copied: boolean;
  t: (key: MessageKey) => string;
  themeColor: string;
  userMetaButtonStyle: React.CSSProperties;
  /** 距上一行的外边距；由 `turnFooterMarginTop` 按上一行类型决定。 */
  marginTop: string;
  /** 仅消息流最后一行传状态条；历史轮不传，右侧为空。 */
  right?: ReactNode;
  onCopy: () => void;
  onFork?: () => void;
};

export function SessionViewerTurnActions({
  time,
  durationLabel,
  copied,
  t,
  themeColor,
  userMetaButtonStyle,
  marginTop,
  right,
  onCopy,
  onFork,
}: SessionViewerTurnActionsProps) {
  return (
    <SessionViewerActionRow
      marginTop={marginTop}
      right={right}
      testId="turn-actions-row"
      left={
        <span
          data-testid="turn-actions"
          style={{
            display: "inline-flex",
            flexWrap: "nowrap",
            alignItems: "center",
            gap: "4px",
            lineHeight: "16px",
            maxWidth: "100%",
            minWidth: 0,
            fontSize: "10px",
            color: "var(--text-secondary)",
            opacity: 0.5,
          }}
        >
          <span
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: "4px",
              flexShrink: 0,
            }}
          >
            <button
              type="button"
              onClick={onCopy}
              style={userMetaButtonStyle}
              aria-label={t("session.copyMarkdown")}
              title={t("session.copyMarkdown")}
            >
              {copied ? (
                <span
                  aria-hidden="true"
                  style={{
                    fontSize: "13px",
                    fontWeight: 800,
                    lineHeight: 1,
                    color: themeColor,
                  }}
                >
                  ✓
                </span>
              ) : (
                <svg
                  xmlns="http://www.w3.org/2000/svg"
                  width="14"
                  height="14"
                  viewBox="0 0 24 24"
                  aria-hidden="true"
                >
                  <path
                    fill="currentColor"
                    d="M20 2H10c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2m0 12H10V4h10z"
                  />
                  <path
                    fill="currentColor"
                    d="M14 20H4V10h2V8H4c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2v-2h-2z"
                  />
                </svg>
              )}
            </button>
            {onFork ? (
              <button
                type="button"
                onClick={onFork}
                style={userMetaButtonStyle}
                aria-label={t("session.forkFromMessage")}
                title={t("session.forkFromMessage")}
              >
                <ForkIcon />
              </button>
            ) : null}
          </span>
          <span
            data-testid="turn-meta-time"
            style={{
              display: "inline-flex",
              alignItems: "center",
              minHeight: "16px",
              lineHeight: "16px",
              minWidth: 0,
              maxWidth: "100%",
              whiteSpace: "nowrap",
              overflow: "hidden",
              textOverflow: "ellipsis",
              fontVariantNumeric: "tabular-nums",
            }}
          >
            {time}
            {durationLabel ? ` ${durationLabel}` : ""}
          </span>
        </span>
      }
    />
  );
}
