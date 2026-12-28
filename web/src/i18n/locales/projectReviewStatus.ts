import type { Locale } from "../types";

const labels: Record<Locale, Record<string, string>> = {
  "zh-CN": {
    owner_complete: "负责人已裁决完成，待核验", owner_supplement: "负责人要求补证", owner_repair: "负责人要求返修",
    owner_block: "负责人保留阻塞", review_not_requested: "尚未复核", review_not_passed: "复核未通过",
    review_invalid_output: "复核输出格式错误", review_recorded: "已有通过记录", review_running: "复核中",
    review_timeout: "复核超时", review_failed: "复核执行失败", review_unknown: "复核结果未知",
    review_stale: "验收依据已过期", scope_conflict: "登记范围冲突", evidence_missing: "缺少验收证据",
    auto_register: "验收预检通过，待补登记", ready: "验收预检通过", approval_pending: "等待审批",
    action_running: "原动作处理中", action_unknown: "原动作结果未知", completion_unknown: "完成结果未知",
    completion_applied: "完成已生效，回执待恢复", completed: "已完成", cancelled: "已取消", archived: "已归档",
    unavailable: "暂时无法核对验收状态",
  },
  "en-US": {
    owner_complete: "Owner chose completion · check pending", owner_supplement: "Owner requested additional evidence",
    owner_repair: "Owner requested repair", owner_block: "On hold by owner", review_not_requested: "Review not requested",
    review_not_passed: "Review did not pass", review_invalid_output: "Invalid review output format", review_recorded: "Pass recorded",
    review_running: "Review in progress", review_timeout: "Review timed out", review_failed: "Review failed",
    review_unknown: "Review outcome unknown", review_stale: "Stale evidence", scope_conflict: "Acceptance scope conflict",
    evidence_missing: "Missing acceptance evidence", auto_register: "Precheck passed · registration incomplete",
    ready: "Precheck passed", approval_pending: "Awaiting approval", action_running: "Action in progress",
    action_unknown: "Action outcome unknown", completion_unknown: "Completion outcome unknown",
    completion_applied: "Completion took effect · receipt pending", completed: "Completed", cancelled: "Cancelled",
    archived: "Archived", unavailable: "Cannot verify acceptance",
  },
};

export function projectReviewLabel(locale: Locale, state: string): string | undefined {
  return labels[locale][state];
}
