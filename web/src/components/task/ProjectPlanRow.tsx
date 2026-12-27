import { useI18n } from "../../i18n";
import type { ProjectPlan, ProjectPlanEntry } from "../../shared/taskTypes";
import { DisclosureSummary } from "../common/ChevronIcon";
import { MarkdownViewer } from "../common/MarkdownViewer";

type ProjectPlanRowProps = {
  root: string;
  plan: ProjectPlan;
  onRecovery?: () => void;
  counts?: { done: number; total: number };
};

// Only format single-line, plain-language arrow sequences. Preserve authored Markdown.
function roadmapSteps(text: string) {
  if (/[\n\r`*#_[\]<>|~\\]/.test(text) || /^([-+] |\d+[.)] )/.test(text)) return null;
  const steps = text.split(" → ").map(step => step.trim());
  return steps.length > 1 && steps.every(step => step && !step.includes("→")) ? steps : null;
}

export function planEntries(entries: ProjectPlanEntry[] | undefined, legacy?: string): ProjectPlanEntry[] {
  const items = (entries ?? []).filter((item) => item.title?.trim());
  return items.length ? items : legacy?.trim() ? [{ title: legacy.trim() }] : [];
}

function PlanValues({ items }: { items: ProjectPlanEntry[] }) {
  if (items.length === 1 && !items[0].status?.trim()) return <>{items[0].title}</>;
  return <ul>{items.map((item, index) => <li key={index}>{item.title}{item.status?.trim() && <> — {item.status}</>}</li>)}</ul>;
}

export function ProjectPlanRow({ root, plan, counts, onRecovery }: ProjectPlanRowProps) {
  const { t } = useI18n();
  const goals = planEntries(plan.goals, plan.goal);
  const stages = planEntries(plan.stages, plan.stage);
  const goal = goals[0]?.title;
  const stage = stages[0]?.title;
  const roadmap = plan.roadmap?.trim();
  const summary = stage || goal;
  const steps = roadmap ? roadmapSteps(roadmap) : null;
  const progress = counts?.total ? t("pr.taskProgress", { done: counts.done, total: counts.total }) : "";

  return (
    <details className="pr-plan" name="project-overview">
      <DisclosureSummary style={{ gap: 9 }}>
        <svg className="pr-plan-icon" aria-hidden="true" width="17" height="17" viewBox="0 0 24 24"
          fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
          <rect x="4" y="4" width="16" height="18" rx="3" />
          <rect x="9" y="2" width="6" height="4" rx="1" fill="var(--pr-plan-bg)" />
          <path d="m8 11 1.3 1.3L12 9.5M14.5 11H16M8 17h8" />
        </svg>
        <strong>{t("pr.plan")}</strong>
        {summary && <span className="pr-stage" title={summary}>{summary}</span>}
        {counts && counts.total > 0 && (
          <span className="pr-progress" title={progress}>
            <span className="pr-progress-label">{t("pr.tasksLabel")}</span>
            <span className="pr-track" role="progressbar" aria-label={progress} aria-valuenow={counts.done} aria-valuemax={counts.total}>
              <span style={{ width: (counts.done / counts.total) * 100 + "%" }} />
            </span>
            {counts.done} / {counts.total}
          </span>
        )}
      </DisclosureSummary>
      <div className="pr-plan-body">
        {summary && (
          <dl>
            {stage && <div className="pr-plan-current"><dt>{t("pr.stageLabel")}</dt><dd><PlanValues items={stages} /></dd></div>}
            {goal && (goals.length > 1 || goal !== stage || goals[0].status) && <div><dt>{t("pr.goalLabel")}</dt><dd><PlanValues items={goals} /></dd></div>}
          </dl>
        )}
        {roadmap && (
          <details
            className="pr-plan-roadmap"
            onToggle={({ currentTarget }) => {
              const panel = currentTarget.closest(".pr-plan");
              if (!currentTarget.open) {
                if (panel) panel.scrollTop = 0;
                return;
              }
              const header = panel?.querySelector("summary");
              if (!panel || !header) return;
              // Reveal the first steps without scrolling the surrounding chat.
              const delta = currentTarget.getBoundingClientRect().top - header.getBoundingClientRect().bottom;
              panel.scrollTop += delta;
            }}
          >
            <DisclosureSummary>
              {t("pr.roadmap")}
              {steps && <span className="pr-step-count">{t("pr.steps", { count: steps.length })}</span>}
            </DisclosureSummary>
            {steps ? (
              <ol>{steps.map((step, index) => <li key={index}>{step}</li>)}</ol>
            ) : <MarkdownViewer content={roadmap} root={root} />}
          </details>
        )}
        {!summary && !roadmap && <p>{t("pr.noPlan")}</p>}
        {onRecovery && <button type="button" className="pr-older" onClick={onRecovery}>{t("pr.recovery")}</button>}
      </div>
    </details>
  );
}
