import type { KanbanTask } from "../../shared/taskTypes";
import type { WorkflowRunNodeRuns } from "../../shared/taskComments";

export type TaskExecutor = { id: string; agent: string; model?: string; sessionKey: string };

// Only a running row in the engine's bound run identifies a current worker.
export function currentTaskExecutors(task: KanbanTask, runId: string, runs: WorkflowRunNodeRuns[]): TaskExecutor[] {
  if (task.status !== "running" || !runId) return [];
  const run = runs.find(item => item.id === runId && item.task_id === task.id);
  if (!run) return [];
  return (run.runflow_nodes ?? []).filter(row => row.runflow_id === runId && row.status === "running" && !!row.agent?.trim() && !!row.session_key?.trim())
    .map(row => ({ id: row.id, agent: row.agent!.trim(), model: row.model?.trim(), sessionKey: row.session_key!.trim() }));
}
