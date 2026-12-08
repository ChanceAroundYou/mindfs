import React from "react";
import { useI18n } from "../../i18n/index";
import type { ActionApproval, ApprovalDecision } from "../../shared/approvalTypes";
import { approvalCardView, type ApprovalCardTone } from "./actionApprovalCardView";

export type ActionApprovalCardProps = {
  approval: ActionApproval;
  onDecide: (decision: ApprovalDecision) => void;
  deciding?: boolean;
};

const toneBorder: Record<ApprovalCardTone, string> = {
  pending: "color-mix(in srgb, var(--accent-color) 40%, transparent)",
  progress: "color-mix(in srgb, var(--accent-color) 24%, transparent)",
  done: "color-mix(in srgb, #22c55e 40%, transparent)",
  error: "color-mix(in srgb, #ef4444 45%, transparent)",
  muted: "var(--border-color)",
};

const toneText: Record<ApprovalCardTone, string> = {
  pending: "var(--accent-color)",
  progress: "var(--accent-color)",
  done: "#16a34a",
  error: "#dc2626",
  muted: "var(--text-secondary)",
};

/**
 * ActionApprovalCard 渲染一张审批卡。状态分支集中在 approvalCardView，
 * 这里只负责把结果画出来并把决策回传上层。
 */
export function ActionApprovalCard({ approval, onDecide, deciding = false }: ActionApprovalCardProps) {
  const { t } = useI18n();
  const view = approvalCardView(approval.status);

  return (
    <div
      style={{
        width: "100%",
        minWidth: 0,
        borderRadius: "10px",
        border: `1px solid ${toneBorder[view.tone]}`,
        background: "color-mix(in srgb, var(--bg-primary) 92%, transparent)",
        overflow: "hidden",
      }}
    >
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 8,
          padding: "6px 10px",
          borderBottom: "1px solid var(--border-color)",
        }}
      >
        <span style={{ fontSize: 12, fontWeight: 600, color: "var(--text-primary)" }}>
          {approval.summary || t("task.approval.title")}
        </span>
        <span style={{ fontSize: 12, fontWeight: 600, color: toneText[view.tone] }}>
          {t(view.labelKey)}
        </span>
      </div>
      <div style={{ padding: "10px", display: "flex", flexDirection: "column", gap: 8 }}>
        {approval.reason ? (
          <div style={{ fontSize: 12, color: "var(--text-secondary)", whiteSpace: "pre-wrap" }}>
            {approval.reason}
          </div>
        ) : null}
        {approval.status === "failed" && approval.execution_error ? (
          <div style={{ fontSize: 12, color: toneText.error, whiteSpace: "pre-wrap" }}>
            {approval.execution_error}
          </div>
        ) : null}
        {view.showButtons ? (
          <div style={{ display: "flex", gap: 8, justifyContent: "flex-end" }}>
            <button
              type="button"
              disabled={deciding}
              onClick={() => onDecide("reject")}
              style={{
                padding: "4px 12px",
                fontSize: 12,
                borderRadius: 6,
                border: "1px solid var(--border-color)",
                background: "transparent",
                color: "var(--text-secondary)",
                cursor: deciding ? "default" : "pointer",
                opacity: deciding ? 0.5 : 1,
              }}
            >
              {t("task.approval.reject")}
            </button>
            <button
              type="button"
              disabled={deciding}
              onClick={() => onDecide("approve")}
              style={{
                padding: "4px 12px",
                fontSize: 12,
                borderRadius: 6,
                border: "1px solid color-mix(in srgb, var(--accent-color) 45%, transparent)",
                background: "var(--accent-color)",
                color: "#fff",
                cursor: deciding ? "default" : "pointer",
                opacity: deciding ? 0.5 : 1,
              }}
            >
              {deciding ? t("task.approval.deciding") : t("task.approval.approve")}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}