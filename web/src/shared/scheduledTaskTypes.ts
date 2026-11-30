export type ScheduledAgentTask = {
  id: string;
  root_id: string;
  name: string;
  enabled: boolean;
  task_cron: string;
  agent: string;
  model?: string;
  mode?: string;
  effort?: string;
  fast_service?: "" | "on" | "off";
  workflow_id: string;
  workflow_version_id?: string;
  prompt: string;
  new_session_cron?: string;
  session_key?: string;
  last_run_at?: string;
  last_success_at?: string;
  last_error?: string;
  last_session_reset_at?: string;
  next_run_at?: string;
  next_new_session_at?: string;
  running?: boolean;
  created_at: string;
  updated_at: string;
};

/**
 * A task is runnable only when it pins both a workflow and a published
 * version. Legacy Agent/Prompt tasks have neither, and partially saved tasks
 * have only one; both must stay visible but non-runnable.
 */
export function hasRunnableWorkflow(task: { workflow_id?: string; workflow_version_id?: string }): boolean {
  return Boolean(task.workflow_id?.trim() && task.workflow_version_id?.trim());
}
