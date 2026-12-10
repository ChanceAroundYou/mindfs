import React from "react";
import { useI18n } from "../../i18n/index";
import type { TaskCompletionView } from "../../shared/taskCompletion";
import { completionRows, completionStatusKey, completionVerdictKey } from "./taskCompletionModel";

// 完成证据清单（Plan 2026-11-20 Task 8）：只读证据行，回答「这一轮还差什么」。
//
// 两种来源必须分开标：机检项（契约）是硬证据；复核结论是模型判定，标签写死
// 「模型判定」，不能让它看起来和机检一样可信。
//
// 只在胶囊展开后渲染（见 TaskCompletionEntry）。所以这里不再重复「完成证据」
// 标题 —— 胶囊已经写着；正文只留状态与复核结论。
//
// 2026-12-10 用户截图：「这些内容也没必要呈现」—— 逐条缺口（哪一项没过、卡在哪）
// 从展示层下线。它是排障细节，长任务会把详情页底部铺成一堵清单；数据仍在
// completion 快照里，后端判定与补做行为不变。
export function TaskCompletionChecklist({ completion }: { completion: TaskCompletionView | null }) {
  const { t } = useI18n();
  if (!completion || !completion.present) return null;

  const rows = completionRows(completion);
  const statusKey = completionStatusKey(completion.status);
  const verdictKey = completionVerdictKey(completion.verifier_verdict);
  const nothingFailed = rows.every((row) => row.pass);

  return (
    <div
      data-testid="task-completion-checklist"
      style={{ display: "flex", flexDirection: "column", gap: "6px", minWidth: 0, fontSize: "12px" }}
    >
      <div style={{ display: "flex", alignItems: "baseline", gap: "8px", flexWrap: "wrap" }}>
        <span style={{ fontWeight: 600 }}>{statusKey ? t(statusKey) : completion.status}</span>
        {completion.needs_user ? (
          <span data-testid="task-completion-needs-user" style={needsUserTagStyle}>
            {t("task.completion.needsUser")}
          </span>
        ) : null}
      </div>
      {nothingFailed ? (
        <div style={{ color: "var(--text-secondary)" }}>{t("task.completion.allPassed")}</div>
      ) : null}
      {verdictKey ? (
        <div
          data-testid="task-completion-verdict"
          style={{ display: "flex", alignItems: "baseline", gap: "6px" }}
        >
          <span
            style={{
              fontSize: "10px",
              padding: "1px 4px",
              borderRadius: "4px",
              border: "1px solid var(--border-color)",
              color: "var(--text-secondary)",
            }}
          >
            {t("task.completion.modelVerdict")}
          </span>
          <span>{t(verdictKey)}</span>
        </div>
      ) : null}
    </div>
  );
}

// 「待你确认」是中性标签：缺口不是失败，不能画成告警色。
const needsUserTagStyle: React.CSSProperties = {
  fontSize: "10px",
  padding: "0 4px",
  borderRadius: "4px",
  border: "1px solid var(--border-color)",
  color: "var(--text-secondary)",
  whiteSpace: "nowrap",
};
