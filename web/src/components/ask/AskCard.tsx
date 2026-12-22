import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import type { PendingAskPayload } from "../../shared/taskTypes";

// 统一 AskCard 的审批模式（计划第十章 10.2、15.4）：
// Action 审批、Workflow Gate、无任务/无源会话审批都渲染这一张卡，
// 任务详情、全局待办与会话页共用，不再维护独立的审批卡片体系。

export type AskCardDecision = "approve" | "reject";

export type AskCardProps = {
  ask: PendingAskPayload;
  busy?: boolean;
  error?: string | null;
  /** 测试/demo 钩子：按钮与输入框 testid 前缀，默认 `ask-card`。 */
  testIdPrefix?: string;
  /** 卡片顶部附加上下文（例如所属节点或任务）。 */
  meta?: React.ReactNode;
  onDecide: (action: AskCardDecision, note: string) => void;
};

export function AskCard({
  ask,
  busy = false,
  error,
  testIdPrefix = "ask-card",
  meta,
  onDecide,
}: AskCardProps) {
  const { t } = useI18n();
  const [note, setNote] = useState("");
  const summary = ask.action_summary || ask.action_kind || ask.node_id || ask.id;
  const reason = String(ask.action_reason || "").trim();

  return (
    <div data-testid={`${testIdPrefix}-card`} data-ask-id={ask.id}>
      {meta ? <div style={metaStyle}>{meta}</div> : null}
      <div style={summaryStyle}>{summary}</div>
      {reason ? <div style={reasonStyle}>{reason}</div> : null}
      <label style={noteLabelStyle}>
        <span>{t("task.pendingAsk.noteLabel")}</span>
        <textarea
          data-testid={`${testIdPrefix}-note`}
          value={note}
          disabled={busy}
          rows={2}
          onChange={(event) => setNote(event.target.value)}
          placeholder={t("task.pendingAsk.notePlaceholder")}
          style={noteStyle}
        />
      </label>
      <div style={buttonRowStyle}>
        <button
          type="button"
          data-testid={`${testIdPrefix}-approve`}
          disabled={busy}
          onClick={() => onDecide("approve", note)}
          style={buttonStyle}
        >
          {busy ? t("task.approval.deciding") : t("task.approval.approve")}
        </button>
        <button
          type="button"
          data-testid={`${testIdPrefix}-reject`}
          disabled={busy}
          onClick={() => onDecide("reject", note)}
          style={buttonStyle}
        >
          {t("task.approval.reject")}
        </button>
      </div>
      {error ? (
        <div data-testid={`${testIdPrefix}-error`} role="alert" style={errorStyle}>
          {error}
        </div>
      ) : null}
    </div>
  );
}

const metaStyle: React.CSSProperties = { fontSize: 11, color: "var(--text-secondary)", marginBottom: 4 };
const summaryStyle: React.CSSProperties = { fontSize: 12, marginBottom: 4 };
const reasonStyle: React.CSSProperties = { fontSize: 12, color: "var(--text-secondary)", marginBottom: 4 };
const noteLabelStyle: React.CSSProperties = { display: "block", fontSize: 11, color: "var(--text-secondary)" };
const noteStyle: React.CSSProperties = { width: "100%", fontSize: 12, marginTop: 2 };
const buttonRowStyle: React.CSSProperties = { display: "flex", gap: 6, marginTop: 6 };
const buttonStyle: React.CSSProperties = { fontSize: 12 };
const errorStyle: React.CSSProperties = { fontSize: 12, color: "var(--status-bad, #dc2626)" };
