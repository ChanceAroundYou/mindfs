// 审批卡的前端共享类型。放在 shared/ 而不是 services/：组件层不许直接 import services，
// 类型必须从 shared 取（见 web/tests/reviewer-architecture-rules.test.mjs）。

export type ApprovalStatus =
  | "pending"
  | "approved"
  | "executing"
  | "executed"
  | "rejected"
  | "cancelled"
  | "expired"
  | "failed";

export type ActionApproval = {
  id: string;
  origin_node: string;
  target_node: string;
  action_kind: string;
  summary: string;
  reason: string;
  caller_role: string;
  origin_session_key?: string;
  status: ApprovalStatus;
  execution_error?: string;
  expires_at: string;
  updated_at: string;
  // 其余字段服务端会带，前端按需可选读取。
  user_id?: string;
  origin_root_id?: string;
  origin_task_id?: string;
  target_root_id?: string;
  decision_note?: string;
  decided_at?: string;
  execution_status?: number;
  executed_at?: string;
  created_at?: string;
};

export type ApprovalDecision = "approve" | "reject";
