import type { KanbanTask } from "../../shared/taskTypes";

export type ManagedTasks = { task_id: string; review?: { run_id: string; state: string } }[] | undefined;
export type ManagedTask = { task: KanbanTask; review?: { run_id: string; state: string } };

function taskPriority(task: KanbanTask): number {
  // Finished cards stay finished even if a historical error is still present.
  if (task.status === "success" || task.status === "cancelled") return 4;
  if (task.pending_asks?.length || task.pending_approval || task.router_ask) return 0;
  if (task.last_error || task.router_alert || task.workflow_retryable ||
      task.latest_attention?.severity === "warning" || task.latest_attention?.severity === "error") return 1;
  if (task.status === "running") return 2;
  return 3;
}

// The task board is authoritative. Workspace summaries annotate current tasks,
// but cannot add unmanaged, archived, or cross-node cards.
export function managedTasks(root: string, node: string, tasks: KanbanTask[], summaries: ManagedTasks, projectID?: string): ManagedTask[] {
  if (!root || !node) return [];
  const reviews = new Map(summaries?.map(item => [item.task_id, item.review]));
  const seen = new Set<string>();
  const result: Array<ManagedTask & { index: number }> = [];
  tasks.forEach((task, index) => {
    if (!task.id || task.root_id !== root || task.archived_at || (task._nodeId && task._nodeId !== node) || seen.has(task.id)) return;
    if (!task.project_managed) return;
    if (projectID && task.project_id && projectID !== task.project_id) return;
    seen.add(task.id);
    result.push({ task, review: reviews.get(task.id), index });
  });
  result.sort((a, b) => taskPriority(a.task) - taskPriority(b.task) || a.index - b.index);
  return result.map(({ task, review }) => ({ task, review }));
}
