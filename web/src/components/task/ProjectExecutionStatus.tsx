import { useI18n } from "../../i18n/index";
import type { KanbanTask } from "../../shared/taskTypes";

type Props = { task?: KanbanTask; unavailable?: boolean };

export function ProjectExecutionStatus({ task, unavailable }: Props) {
  const { t } = useI18n();
  const approval = Boolean(task?.pending_approval?.kind === "gate" || task?.pending_asks?.some(a => a.source === "action_gate" || a.source === "workflow_gate"));
  const key = approval ? "task.projectRun.approval" : unavailable ? "task.projectRun.unknown" :
    task?.status === "running" ? "task.projectRun.inflight" : task?.started_at ? "task.projectRun.unknown" : "task.projectRun.notStarted";
  return <div role="status" data-testid="project-execution-status">
    <div>{t(key)}</div>
    {task?.pending_reason && <div>{task.pending_reason}</div>}
  </div>;
}
