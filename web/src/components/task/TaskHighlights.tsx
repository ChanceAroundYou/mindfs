import { useI18n } from "../../i18n";
import type { KanbanTask } from "../../shared/taskTypes";
import type { TaskExecutor } from "./taskExecutors";

/** Only show facts supplied by the task, including on older servers. */
export function taskHighlights(task: KanbanTask) {
  const active = task.status !== "success" && task.status !== "cancelled";
  const askText = active ? task.pending_asks?.flatMap(a => a.questions?.map(q => q.question).filter(Boolean) ?? [])[0]
    || task.router_ask?.question || task.pending_approval?.title : undefined;
  const ask = askText || (active && (task.pending_asks?.length || task.router_ask || task.pending_approval) ? "" : undefined);
  return {
    change: task.latest_attention?.body,
    result: task.result_summary,
    ask,
    blocked: task.status === "pending" ? task.pending_reason : undefined,
  };
}

export function TaskHighlights({ task, executors, onOpenSession }: { task: KanbanTask; executors: TaskExecutor[]; onOpenSession: (key: string) => void }) {
  const { t } = useI18n();
  const facts = taskHighlights(task);
  return <section data-testid="task-highlights" aria-label={t("task.highlights")} style={{ display: "grid", gap: 4, padding: "8px 10px", border: "1px solid var(--border-color)", borderRadius: 8, fontSize: 12, overflowWrap: "anywhere" }}>
    <div><strong>{t("task.executor")}：</strong>{executors.length ? executors.map((executor, index) => <span key={executor.id}>
      {index > 0 ? "、" : ""}<button type="button" onClick={() => onOpenSession(executor.sessionKey)} style={{ border: 0, padding: 0, background: "transparent", color: "var(--accent-color)", cursor: "pointer" }}>{[executor.agent, executor.model].filter(Boolean).join(" · ")}</button>
    </span>) : t("task.executorUnknown")}</div>
    {facts.change && <div><strong>{t("task.change")}：</strong>{facts.change}</div>}
    {facts.blocked && <div><strong>{t("task.pendingReason")}：</strong>{facts.blocked}</div>}
    {facts.ask !== undefined && <div><strong>{t("task.awaitingDecision")}：</strong>{facts.ask || t("task.decisionPending")}</div>}
    {facts.result && <div><strong>{t("task.result")}：</strong>{facts.result}</div>}
  </section>;
}
