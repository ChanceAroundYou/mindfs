import type { ActionApproval } from "../services/approvals/approvalApi";
import { upsertApproval } from "../services/approvals/approvalStore";

export type ApprovalWSPayload = { approval?: ActionApproval };
export type SetApprovals = (updater: (prev: ActionApproval[]) => ActionApproval[]) => void;

/**
 * createRealtimeWsApprovalHandlers 把 approval.created / approval.updated 两条 WS 事件
 * 归一到按 id 增量替换。列表的持有者（审批面板）把 setApprovals 传进来即可。
 *
 * 只 upsert 单条：事件丢失或节点失败时，其余卡必须原样保留，绝不整体替换。
 */
export function createRealtimeWsApprovalHandlers(setApprovals: SetApprovals): {
  "approval.created": (payload: ApprovalWSPayload) => void;
  "approval.updated": (payload: ApprovalWSPayload) => void;
} {
  const apply = (payload: ApprovalWSPayload) => {
    const approval = payload?.approval;
    if (!approval || !approval.id) return;
    setApprovals((prev) => upsertApproval(prev, approval));
  };
  return {
    "approval.created": apply,
    "approval.updated": apply,
  };
}