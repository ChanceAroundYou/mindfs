import type { KanbanTask } from "../../shared/taskTypes";

export type ManagedTasks = { task_id: string; review?: { run_id: string; state: string } }[] | undefined;
export type ManagedTask = { task: KanbanTask; review?: { run_id: string; state: string } };

function compareTaskOrder(a: ManagedTask & { index: number }, b: ManagedTask & { index: number }) {
  const aNumber = Number(a.task.task_number);
  const bNumber = Number(b.task.task_number);
  const aHasNumber = Number.isFinite(aNumber) && aNumber > 0;
  const bHasNumber = Number.isFinite(bNumber) && bNumber > 0;
  if (aHasNumber && bHasNumber && aNumber !== bNumber) return aNumber - bNumber;
  if (aHasNumber !== bHasNumber) return aHasNumber ? -1 : 1;
  const created = String(a.task.created_at || "").localeCompare(String(b.task.created_at || ""));
  return created || String(a.task.id).localeCompare(String(b.task.id)) || a.index - b.index;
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
  result.sort(compareTaskOrder);
  return result.map(({ task, review }) => ({ task, review }));
}
