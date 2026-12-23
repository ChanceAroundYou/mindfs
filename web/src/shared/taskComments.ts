// 留言板与运行视图的共享类型（components 与 services 共用）。
//
// 为什么单独放 shared：仓库规则禁止 components 直接 import services
// （web/tests/reviewer-architecture-rules.test.mjs 钉住）。类型与纯函数放这里，
// 带副作用的取数留在 services/task/runView.ts。
//
// 对话式 TaskActivity 已随活动流退役（S9）：任务对话改读 Router 会话转录
// （shared/taskMessages.ts），提问/审批统一走 pending_asks。

import type { I18nContextValue } from "../i18n/types";
import type { WorkflowGraph } from "./workflowModel";

export type WorkflowChoice = "specified" | "disabled" | "empty";

export type TaskExecutionEngine = {
  task_id: string;
  engine: "conversation" | "workflow" | string;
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
  /** 这一轮自己的节点执行行（后端键 runflow_nodes；旧键 node_runs 已退役）。 */
  runflow_nodes?: NodeRunPayload[];
  trajectory?: RouterRunProjectionPayload;
};

// 后端 workflow_types.go 的 RunflowNode 原样映射。展示层直接复用这一份类型
// （runTimelineTypes 只做别名），避免两处字段各写一遍后漂移。
export type WorkflowNodeSessionOperation = "bind" | "unbind" | "new_session" | "restore_history";

export type WorkflowNodeSessionHistoryEntry = {
  session_key: string;
  switched_at?: string;
  reason?: string;
};

export type NodeRunPayload = {
  id: string;
  runflow_id: string;
  graph_node_id: string;
  loop_path?: string;
  iteration?: number;
  agent?: string;
  model?: string;
  session_history?: string[];
  session_switch_history?: WorkflowNodeSessionHistoryEntry[];
  session_key?: string;
  status: string;
  input?: Record<string, unknown> | string;
  output?: Record<string, unknown> | string;
  error?: string;
  started_at?: string;
  finished_at?: string;
  worktree_id?: string;
  worktree_path?: string;
  worktree_branch?: string;
};

