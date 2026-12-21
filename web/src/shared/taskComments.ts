// 留言板与运行视图的共享类型（components 与 services 共用）。
//
// 为什么单独放 shared：仓库规则禁止 components 直接 import services
// （web/tests/reviewer-architecture-rules.test.mjs 钉住）。类型与纯函数放这里，
// 带副作用的取数留在 services/task/runView.ts。

import type { I18nContextValue } from "../i18n/types";
import type { WorkflowGraph } from "./workflowModel";

export type WorkflowChoice = "specified" | "disabled" | "empty";

// 对话式 Agent 回复的生命周期状态（kanban.ActivityStatus*）。
// 用户留言与系统事件不带状态，所以字段可选。
export type ActivityStatus = "pending" | "running" | "completed" | "failed" | "cancelled" | "waiting_user";

/** HumanGate 的专用决定；普通留言永远不能代替它（后端 D4）。 */
export type HumanGateDecision = "approve" | "reject";

export type TaskActivity = {
  id: string;
  task_id: string;
  root_id?: string;
  type: string;
  author: string;
  role: "user" | "agent" | "system" | string;
  body: string;
  workflow_choice: WorkflowChoice | string;
  workflow_version_id?: string;
  // runflow_id / node_id 是运行证据关联：runflow 实例与 Node 实例身份。
  // DB 列名沿用旧名，线上只认这两个名字。
  runflow_id?: string;
  node_id?: string;
  status?: ActivityStatus | string;
  summary?: string;
  // severity 只对提醒（attention）有意义：info / warning / error，空串等价 info。
  // 详情面板据此给正文和类型胶囊着色；其他活动类型不写这一项。
  severity?: "info" | "warning" | "error" | string;
  // class 是提醒的可见层级（S3 安静默认）：needs_you / diagnostic / progress。
  // 空串等价 needs_you；只影响对话流分流，不参与任何状态判断。
  class?: "needs_you" | "diagnostic" | "progress" | string;
  session_key?: string;
  // payload_json 是 question / human_gate 卡的结构化内容（问题、选项、审批说明）。
  // 后端按原样透传，前端只解析自己要用的键；解析失败按空对象处理。
  payload_json?: string;
  tool_use_id?: string;
  // Router 归属（Plan 2026-11-14）：回复绑定到触发它的留言，purpose 区分
  // chat/progress/reply/result。运行期事件的汇报是 purpose=progress：
  // 同一留言下它会与结算回复重复展示同一条结果句，前端据此折叠。
  reply_to_id?: string;
  purpose?: "chat" | "progress" | "reply" | "result" | string;
  router_decision_id?: string;
  ordinal?: number;
  hidden?: boolean;
  created_at: string;
  updated_at?: string;
  // 终态时刻；已完成 Agent 回复的唯一排序键。摘要/正文异步更新只改
  // updated_at，不改 completed_at，因此气泡不会在内容落地后再次移动。
  completed_at?: string;
};

export type TaskExecutionEngine = {
  task_id: string;
  engine: "legacy" | "workflow" | string;
  runflow_id?: string;
};

export type WorkflowRunPayload = {
  id: string;
  task_id: string;
  version?: string;
  revision: number;
  /**
   * 运行快照里的完整 WorkflowDefinition：节点带 params（Loop 的内层图就在
   * node.params.graph 里），画布与 inspector 可直接消费。只读展示层（运行视图
   * 时间线）仍按结构子集读取，不受影响。
   */
  graph?: WorkflowGraph;
  node_states?: Record<string, string>;
  node_outputs?: Record<string, Record<string, unknown>>;
  /** 运行视图表头：这一轮用的是哪个工作流（后端解析版本 id 得到）。 */
  workflow_id?: string;
  workflow_name?: string;
  /** published | adhoc；旧 Run 没有版本时为空。 */
  workflow_source?: string;
  created_at?: string;
  updated_at?: string;
};

/** Compact diagnostic projection rebuilt from the router event ledger. */
export type RouterRunProjectionPayload = {
  runflow_id: string;
  task_id: string;
  status: string;
  segments: RouterExecutionSegmentPayload[];
  turns: RouterAgentTurnPayload[];
  // Additive: older projections have no steps (or explicitly null steps).
  steps?: RouterStepPayload[] | null;
};

export type RouterStepPayload = {
  step_id: string;
  turn_id: string;
  kind: "tool" | "file" | "gate" | "reply";
  seq: number;
  event_ids: string[];
};

/** Step kinds use the existing RunTimeline locale domain. */
export function routerStepLabel(kind: unknown, t: I18nContextValue["t"]): string {
  switch (kind) {
    case "tool": return t("task.runTimeline.step.tool");
    case "file": return t("task.runTimeline.step.file");
    case "gate": return t("task.runTimeline.step.gate");
    case "reply": return t("task.runTimeline.step.reply");
    default: return t("task.runTimeline.step.unknown");
  }
}

/** Pick the steps owned by one Agent Turn, preserving the projection's wire order. */
export function routerStepsForTurn(steps: unknown, turnId: string): RouterStepPayload[] {
  if (!Array.isArray(steps) || !turnId) return [];
  return steps.filter((step: unknown): step is RouterStepPayload => {
    if (!step || typeof step !== "object") return false;
    const candidate = step as Partial<RouterStepPayload>;
    return candidate.turn_id === turnId && typeof candidate.step_id === "string" && candidate.step_id.length > 0;
  });
}

export type RouterExecutionSegmentPayload = {
  id: string;
  graph_node_id: string;
  agent?: string;
  model?: string;
  status: string;
  turn_ids: string[];
};

export type RouterAgentTurnPayload = {
  id: string;
  parent_turn_id?: string;
  parent_event_id?: string;
  execution_segment: string;
  agent?: string;
  model?: string;
  status: string;
  event_ids: string[];
};

/**
 * 一轮历史运行：Run 快照 + 这一轮自己的节点执行行。
 *
 * 后端 `/runflow/nodes` 现在按 Run 分组返回，这样多轮任务不会只剩最后一次
 * 执行（旧形状把 `runs` 省掉时，展示层回落到只画当前 Run）。
 */
export type WorkflowRunNodeRuns = WorkflowRunPayload & {
  /** 后端投影的轮次状态；旧形状可能缺字段，展示层按 unknown 处理。 */
  status?: string;
  node_runs?: NodeRunPayload[];
  trajectory?: RouterRunProjectionPayload;
};

// 后端 workflow_types.go 的 RunflowNode 原样映射。展示层直接复用这一份类型
// （runTimelineTypes 只做别名），避免两处字段各写一遍后漂移。
export type NodeRunPayload = {
  id: string;
  runflow_id: string;
  graph_node_id: string;
  loop_path?: string;
  iteration?: number;
  attempt: number;
  agent?: string;
  model?: string;
  session_history?: string[];
  session_key?: string;
  status: string;
  input?: Record<string, unknown> | string;
  output?: Record<string, unknown> | string;
  error?: string;
  started_at?: string;
  finished_at?: string;
  prev_attempt_id?: string;
  worktree_id?: string;
  worktree_path?: string;
  worktree_branch?: string;
};

