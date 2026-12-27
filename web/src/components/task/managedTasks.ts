import type { Workspace } from "../../services/task/projectWorkspace";
import type { KanbanTask } from "../../shared/taskTypes";

export type ManagedPilots = Workspace["pilots"];
export type ManagedTask = { task: KanbanTask; needsAttention: boolean };

function taskPriority(task: KanbanTask): number {
  // Finished cards stay finished even if a historical error is still present.
  if (task.status === "success" || task.status === "cancelled") return 4;
  if (task.pending_asks?.length || task.pending_approval || task.router_ask) return 0;
  if (task.last_error || task.router_alert || task.workflow_retryable ||
      task.latest_attention?.severity === "warning" || task.latest_attention?.severity === "error") return 1;
  if (task.status === "running") return 2;
  return 3;
}

// Pilot rows describe only identifiers from this workspace. Join them to actual
// cards after filtering their root and node; never expose an unmatched identifier.
export function managedTasks(root: string, node: string, tasks: KanbanTask[], pilots: ManagedPilots): ManagedTask[] {
  if (!root || !node) return [];
  const byPilot = new Map<string, boolean>();
  for (const pilot of pilots ?? []) {
    if (!pilot.task_id) continue;
    byPilot.set(pilot.task_id, Boolean(byPilot.get(pilot.task_id)) || pilot.eligible === false);
  }
  const seen = new Set<string>();
  const result: Array<ManagedTask & { index: number }> = [];
  tasks.forEach((task, index) => {
    if (!task.id || task.root_id !== root || task.archived_at || (task._nodeId && task._nodeId !== node) || seen.has(task.id)) return;
    if (!task.project_managed && !byPilot.has(task.id)) return;
    seen.add(task.id);
    result.push({ task, needsAttention: byPilot.get(task.id) === true, index });
  });
  result.sort((a, b) => taskPriority(a.task) - taskPriority(b.task) || a.index - b.index);
  return result.map(({ task, needsAttention }) => ({ task, needsAttention }));
}
