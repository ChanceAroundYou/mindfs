import { useI18n } from "../../i18n";
import type { ProjectPlan } from "../../shared/taskTypes";
import { DisclosureSummary } from "../common/ChevronIcon";
import { MarkdownViewer } from "../common/MarkdownViewer";

type ProjectPlanRowProps = {
  root: string;
  plan: ProjectPlan;
  counts?: { done: number; total: number };
};

export function ProjectPlanRow({ root, plan, counts }: ProjectPlanRowProps) {
  const { t } = useI18n();
  const goal = plan.goal?.trim();
  const stage = plan.stage?.trim();
  const roadmap = plan.roadmap?.trim();
  const summary = stage || goal;
  const progress = counts?.total ? t("pr.taskProgress", { done: counts.done, total: counts.total }) : "";

  return (
    <details className="pr-plan">
      <DisclosureSummary tree>
        <strong>{t("pr.plan")}</strong>
        {summary && <span className="pr-stage" title={summary}>· {summary}</span>}
        {counts && counts.total > 0 && (
          <span className="pr-progress" title={progress}>
            <span className="pr-track" role="progressbar" aria-label={progress} aria-valuenow={counts.done} aria-valuemax={counts.total}>
              <span style={{ width: (counts.done / counts.total) * 100 + "%" }} />
            </span>
            {counts.done} / {counts.total}
          </span>
        )}
      </DisclosureSummary>
      <div className="pr-plan-body">
        {goal && <p>{goal}</p>}
        {stage && <p>{t("pr.currentStage", { stage })}</p>}
        {roadmap && <MarkdownViewer content={roadmap} root={root} />}
        {!summary && !roadmap && <p>{t("pr.noPlan")}</p>}
      </div>
    </details>
  );
}
