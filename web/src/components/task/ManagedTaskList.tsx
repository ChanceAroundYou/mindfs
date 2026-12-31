import { useI18n } from "../../i18n";
import { projectReviewLabel } from "../../i18n/locales/projectReviewStatus";
import type { KanbanTask, TaskStatus } from "../../shared/taskTypes";
import { DisclosureSummary } from "../common/ChevronIcon";
import { managedTasks, type ManagedTasks } from "./managedTasks";
import { taskHighlights } from "./TaskHighlights";

type Props = {
  root: string;
  node: string;
  projectID?: string;
  tasks: KanbanTask[];
  managedTasks: ManagedTasks;
  firstInputs?: Record<string, string>;
  onOpenTask?: (task: KanbanTask) => void;
};

type DisplayStatus = TaskStatus | "waiting";

function displayStatus(task: KanbanTask): DisplayStatus {
  if (task.status !== "success" && task.status !== "cancelled" && (task.pending_asks?.length || task.router_ask || task.pending_approval)) return "waiting";
  return task.status;
}

export function ManagedTaskList({ root, node, projectID, tasks, managedTasks: summaries, firstInputs, onOpenTask }: Props) {
  const { t, locale } = useI18n();
  const entries = managedTasks(root, node, tasks, summaries, projectID);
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
  const first = entries[0].task;
  const firstName = [first.task_number && `#${first.task_number}`, nameFor(first)].filter(Boolean).join(" ");
  const recent = [...entries].sort((a, b) => (b.task.updated_at || "").localeCompare(a.task.updated_at || ""));
  const sections = ([
    ["task.change", "change"], ["task.result", "result"], ["task.awaitingDecision", "ask"],
  ] as const).map(([label, field]) => ({ label, items: recent.filter(({ task }) => field === "ask" ? taskHighlights(task).ask !== undefined : Boolean(taskHighlights(task)[field])).slice(0, 3), field }));
  const summaryStatus = entries.length === 1 ? displayStatus(first) : entries.some(({ task }) => displayStatus(task) === "waiting") ? "waiting" : undefined;
  return <details className="pr-plan pr-managed" name="project-overview">
    <DisclosureSummary style={{ gap: 9 }}>
      <svg className="pr-plan-icon" aria-hidden="true" width="17" height="17" viewBox="0 0 24 24"
        fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
        <path d="M9 6h11M9 12h11M9 18h11" /><path d="M4 6h.01M4 12h.01M4 18h.01" strokeWidth="3" />
      </svg>
      <strong>{t("pr.managedTasks")}</strong>
      <span className="pr-stage" title={firstName}>{firstName}</span>
      <span className="pr-managed-summary" data-status={summaryStatus}>
        {summaryStatus && <span className="pr-managed-summary-status">{summaryStatus === "waiting" ? t("pr.awaitingReply") : labelFor(first, summaryStatus)}</span>}
        <span className="pr-managed-summary-count">{t("pr.taskCount", { count: entries.length })}</span>
      </span>
    </DisclosureSummary>
    {sections.map(({ label, items, field }) => items.length ? <section key={field} data-testid={`project-${field}`} style={{ minWidth: 0, fontSize: 12, padding: "4px var(--plan-pad)", background: "var(--panel-bg)" }}>
      <strong>{t(label)}</strong>
      {items.map(({ task }) => <button key={task.id} type="button" disabled={!onOpenTask} onClick={() => onOpenTask?.(task)}
        style={{ display: "block", width: "100%", textAlign: "left", border: 0, padding: "3px 0", background: "transparent", color: "var(--text-primary)", cursor: onOpenTask ? "pointer" : "default", overflowWrap: "anywhere" }}>
        {[task.task_number && `#${task.task_number}`, nameFor(task)].filter(Boolean).join(" ")} · {taskHighlights(task)[field] || t("task.decisionPending")}
      </button>)}
    </section> : null)}
    <ul className="pr-managed-list">
      {entries.map(({ task, review }) => {
        const name = nameFor(task);
        const status = displayStatus(task);
        const label = review && review.run_id === (task.runflow_id ?? "") && task.status !== "success" && task.status !== "cancelled"
          ? projectReviewLabel(locale, review.state) : undefined;
        const stateLabel = status === "pending" && label ? label : labelFor(task, status);
        const state = <span className="pr-managed-state" data-status={status}>
          {stateLabel}
        </span>;
        return <li key={task.id}>
          <button type="button" className="pr-managed-row" disabled={!onOpenTask} onClick={() => onOpenTask?.(task)} title={name}
            aria-label={[task.task_number && `#${task.task_number}`, name, stateLabel].filter(Boolean).join(" · ")}>
            {!!task.task_number && <span className="pr-managed-number">#{task.task_number}</span>}
            <span className="pr-managed-name" title={name}>{name}</span>
            {state}
            <svg aria-hidden="true" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5">
              <path d="m4 2 4 4-4 4" />
            </svg>
          </button>
        </li>;
      })}
    </ul>
  </details>;
}
