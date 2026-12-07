import type { KanbanTask } from "../../shared/taskTypes";

/**
 * 任务卡上的「等你动手」角标：工作流 human_gate 审批或 Router 提问。
 *
 * 语义在服务端（`Task.PendingApproval` 只下发仍在 waiting_user 的那一条）。
 * 这里只做展示映射：kind → 文案键、是否脉冲。gate 与 RouterAsk 分源 ——
 * 后者只认提问，审批卡只有这个字段能看见。
 */
export type TaskPendingApprovalBadge = {
  key: "human_gate" | "router_question";
  kind: "gate" | "question";
  activityId: string;
  title: string;
  nodeName: string;
};

export function taskPendingApprovalBadge(
  task: Pick<KanbanTask, "pending_approval"> | null | undefined,
): TaskPendingApprovalBadge | null {
  if (!task) return null;
  // 写成 task.pending_approval（而不是 task?.pending_approval），让卡片字段守卫
  // 能从源码里抽出这个读取；投影漏字段时会因此被抓到。
  const approval = task.pending_approval;
  if (!approval) return null;
  const kind = approval.kind === "gate" ? "gate" : "question";
  return {
    key: kind === "gate" ? "human_gate" : "router_question",
    kind,
    activityId: typeof approval.activity_id === "string" ? approval.activity_id : "",
    title: typeof approval.title === "string" ? approval.title.trim() : "",
    nodeName: typeof approval.node_name === "string" ? approval.node_name.trim() : "",
  };
}
