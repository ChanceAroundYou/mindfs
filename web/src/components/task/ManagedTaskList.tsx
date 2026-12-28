import { recoveryText } from "../../i18n/locales/projectAcceptanceRecovery";
import { useI18n } from "../../i18n";
import type { KanbanTask, TaskStatus } from "../../shared/taskTypes";
import { DisclosureSummary } from "../common/ChevronIcon";
import { TaskCardHeading } from "./TaskCardRows";
import { taskCardSurfaceStyle } from "./taskStyles";
import { managedTasks, type ManagedPilots } from "./managedTasks";

type Props = {
  root: string;
  node: string;
  tasks: KanbanTask[];
  pilots: ManagedPilots;
  firstInputs?: Record<string, string>;
  onOpenTask?: (task: KanbanTask) => void;
  onRecovery: (id: string) => void;
};

type DisplayStatus = TaskStatus | "waiting";

function displayStatus(task: KanbanTask): DisplayStatus {
  if (task.status !== "success" && task.status !== "cancelled" && (task.pending_asks?.length || task.router_ask || task.pending_approval)) return "waiting";
  return task.status;
}

export function ManagedTaskList({ root, node, tasks, pilots, firstInputs, onOpenTask, onRecovery }: Props) {
  const { t, locale } = useI18n();
  const entries = managedTasks(root, node, tasks, pilots);
  if (!entries.length) return null;
  const nameFor = (task: KanbanTask) => {
    const name = task.name?.trim();
    if (name && name !== task.id) return name;
    const firstLine = firstInputs?.[task.id]?.split(/\r?\n/)
      .map(line => line.replace(/\[file:\s*[^\]]*\]/g, "").trim())
      .find(line => line && line !== task.id);
    return firstLine || t("task.defaultTitle");
  };
  const labelFor = (task: KanbanTask, status: DisplayStatus) => {
    if (status === "waiting") return t("pr.awaitingReply");
    if (status === "pending") return t(task.started_at ? "task.column.waitingUser" : "task.column.pending");
    return t(`task.status.${status}`);
  };
  const reviews = new Map(pilots?.map(p => [p.task_id, p.review]));
  const first = entries[0].task;
  const firstName = [first.task_number && `#${first.task_number}`, nameFor(first)].filter(Boolean).join(" ");
  const attention = entries.some(entry => entry.needsAttention);
  return <details className="pr-plan pr-managed" name="project-overview">
    <DisclosureSummary style={{ gap: 9 }}>
      <svg className="pr-plan-icon" aria-hidden="true" width="17" height="17" viewBox="0 0 24 24"
        fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
        <path d="M9 6h11M9 12h11M9 18h11" /><path d="M4 6h.01M4 12h.01M4 18h.01" strokeWidth="3" />
      </svg>
      <strong>{t("pr.managedTasks")}</strong>
      <span className="pr-stage" title={firstName}>{firstName}</span>
      <span className="pr-managed-summary" data-status={entries.length === 1 ? displayStatus(first) : undefined}>
        {entries.length === 1 && <span className="pr-managed-summary-status">{labelFor(first, displayStatus(first))}</span>}
        <span className="pr-managed-summary-count">{t("pr.taskCount", { count: entries.length })}</span>
      </span>
      {attention && <span className="pr-managed-dot" title={t("pr.checkAccess")} aria-label={t("pr.checkAccess")} />}
    </DisclosureSummary>
    <ul className="pr-managed-list">
      {entries.map(({ task, needsAttention }) => {
        const name = nameFor(task);
        const status = displayStatus(task);
        const review = reviews.get(task.id);
        const label = review && review.run_id === (task.runflow_id ?? "") && task.status !== "success" && task.status !== "cancelled"
          ? recoveryText(locale, review.state)?.[0] : undefined;
        return <li key={task.id} style={{ ...taskCardSurfaceStyle(task), padding: 0, cursor: "default" }}>
          <button type="button" className="pr-managed-open" disabled={!onOpenTask} onClick={() => onOpenTask?.(task)} title={name}>
            <TaskCardHeading task={task} taskName={name} status={status} statusText={labelFor(task, status)} />
          </button>
          {(needsAttention || label || status === "pending") && (
            <button type="button" className="pr-managed-check" onClick={() => onRecovery(task.id)}>
              <span>{[label || (!needsAttention && t("pr.acceptance")), needsAttention && t("pr.checkAccess")].filter(Boolean).join(" · ")}</span>
              <svg aria-hidden="true" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5">
                <path d="m4 2 4 4-4 4" />
              </svg>
            </button>
          )}
        </li>;
      })}
    </ul>
  </details>;
}
