import type { ApprovalStatus } from "../../shared/approvalTypes";

export type ApprovalCardTone = "pending" | "progress" | "done" | "error" | "muted";

export type ApprovalLabelKey =
  | "task.approval.pending"
  | "task.approval.approving"
  | "task.approval.executed"
  | "task.approval.failed"
  | "task.approval.rejected"
  | "task.approval.cancelled"
  | "task.approval.expired";

export type ApprovalCardView = {
  tone: ApprovalCardTone;
  /** pending 才给批准/拒绝按钮；approving 期间由上层决定是否禁用。 */
  showButtons: boolean;
  /** 卡片标题/状态的 i18n 键，组件用 t(labelKey) 取文案。 */
  labelKey: ApprovalLabelKey;
};

/**
 * approvalCardView 把审批卡状态映射成三个渲染维度：色调、是否可决策、文案键。
 * 组件只消费这个结果，避免状态分支散落在 JSX 里。
 */
export function approvalCardView(status: ApprovalStatus): ApprovalCardView {
  switch (status) {
    case "pending":
      return { tone: "pending", showButtons: true, labelKey: "task.approval.pending" };
    case "approved":
    case "executing":
      return { tone: "progress", showButtons: false, labelKey: "task.approval.approving" };
    case "executed":
      return { tone: "done", showButtons: false, labelKey: "task.approval.executed" };
    case "failed":
      return { tone: "error", showButtons: false, labelKey: "task.approval.failed" };
    case "rejected":
      return { tone: "muted", showButtons: false, labelKey: "task.approval.rejected" };
    case "cancelled":
      return { tone: "muted", showButtons: false, labelKey: "task.approval.cancelled" };
    case "expired":
    default:
      return { tone: "muted", showButtons: false, labelKey: "task.approval.expired" };
  }
}
