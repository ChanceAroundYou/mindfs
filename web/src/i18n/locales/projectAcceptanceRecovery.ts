import type { Locale } from "../types";

const retry = "复核没有给出有效结论。processed 只表示动作已处理，不能据此判定代码或 Worker 失败。请在项目对话用 project_inspect 的 owner_evidence 核读原要求、完整差异和验证证据，再决定补证、返修、阻塞或完成。确认没有在途复核后，负责人可在原授权内通过 project_review 重新复核。";
const retryEN = "No valid verdict. processed only acknowledges the action. It does not indicate a code or Worker failure. Use project_inspect with owner_evidence in project chat to check requirements, the full diff and verification evidence before deciding. When no review is running, the project owner can use project_review within the existing authorization.";

const zh = {
  owner_complete: ["负责人已裁决完成，待核验", "打开验收状态核对当前版本和审批。"],
  owner_supplement: ["负责人要求补证", "请按原裁决补齐验证证据，再用 owner_evidence 核读并重新裁决。"],
  owner_repair: ["负责人要求返修", "核对原要求与差异，按 project_request_repair 单独发起返修。"],
  owner_block: ["负责人保留阻塞", "在项目对话核对待确认项，澄清后重新裁决。"],
  review_not_requested: ["尚未复核", "当前任务没有复核记录。请先核对交付范围。"],
  review_not_passed: ["复核未通过", "在项目对话核对复核发现和缺项，再判断是否需要返修。"],
  review_invalid_output: ["复核输出格式错误", retry],
  review_recorded: ["已有通过记录", "请核对当前交付和登记范围。"],
  review_running: ["复核中", "等待原复核回执，请勿重复提交。"],
  review_timeout: ["复核超时", retry],
  review_failed: ["复核执行失败", retry],
  review_unknown: ["复核结果未知", "核对原复核是否仍在运行。没有在途复核时，负责人可按当前交付通过 project_review 重新复核。"],
  review_stale: ["验收依据已过期", "核对最新要求、Run 和交付文件，按当前范围重新核实并登记。"],
  scope_conflict: ["登记范围冲突", "对照原登记与复核范围，确认后用 project_record_acceptance 登记完整清单。无需返修。"],
  evidence_missing: ["缺少验收证据", "在项目对话核对复核记录和验收清单，补齐可验证的证据。不要派发返修。"],
  auto_register: ["验收预检通过，待补登记", "在项目对话核对当前证据，按 project_complete_task 继续。完成流程会自动补齐登记，无需返修。"],
  ready: ["验收预检通过", "复用已核实的证据，在项目对话按 project_complete_task 继续。"],
  approval_pending: ["等待审批", "在原审批卡上决定，请勿重复申请。"],
  action_running: ["原动作处理中", "等待原动作回执，请勿重复提交。"],
  action_unknown: ["原动作结果未知", "按原动作、任务和 Run 核对回执，请勿重新提交。"],
  completion_unknown: ["完成结果未知", "按原动作、任务和 Run 核对完成回执。核实前不要再次完成或归档。"],
  completion_applied: ["完成已生效，回执待恢复", "已核对原动作的完成记录。等待原回执恢复，请勿再次完成。"],
  completed: ["已完成", "无需再次完成。"],
  cancelled: ["已取消", "任务已结束。"],
  archived: ["已归档", "任务已结束。"],
  unavailable: ["暂时无法核对验收状态", "请刷新核对原记录，勿重复提交。"],
};

type RecoveryMessages = Record<keyof typeof zh, string[]>;
const en: RecoveryMessages = {
  owner_complete: ["Owner chose completion · check pending", "Open recovery to verify the version and approvals."],
  owner_supplement: ["Owner requested additional evidence", "Supply the missing verification, then inspect owner_evidence and decide again."],
  owner_repair: ["Owner requested repair", "Check the requirements and diff before requesting repairs via project_request_repair."],
  owner_block: ["On hold by owner", "Resolve the open questions in project chat before deciding again."],
  review_not_requested: ["Review not requested", "No review on record. Check the delivery scope first."],
  review_not_passed: ["Review did not pass", "Inspect findings and gaps in project chat before deciding on repairs."],
  review_invalid_output: ["Invalid review output format", retryEN],
  review_recorded: ["Pass recorded", "Check the current delivery and acceptance scope."],
  review_running: ["Review in progress", "Wait for the original result. Do not resubmit."],
  review_timeout: ["Review timed out", retryEN],
  review_failed: ["Review failed", retryEN],
  review_unknown: ["Review outcome unknown", "Check the original review. If it is no longer running, the owner can use project_review for the current delivery."],
  review_stale: ["Stale evidence", "Check current requirements, Run and delivery files before registering evidence again."],
  scope_conflict: ["Acceptance scope conflict", "Compare the records with the reviewed scope. Confirm the full list before using project_record_acceptance. No repair needed."],
  evidence_missing: ["Missing acceptance evidence", "Check the review and acceptance records in project chat. Supply verifiable evidence without requesting a repair."],
  auto_register: ["Precheck passed · registration incomplete", "Check the current evidence in project chat. Continue with project_complete_task to register missing items automatically."],
  ready: ["Precheck passed", "Reuse verified evidence and continue with project_complete_task in project chat."],
  approval_pending: ["Awaiting approval", "Decide on the original approval card. Do not submit another request."],
  action_running: ["Action in progress", "Wait for the original receipt. Do not resubmit."],
  action_unknown: ["Action outcome unknown", "Check the original receipt against the action, task and Run. Do not resubmit."],
  completion_unknown: ["Completion outcome unknown", "Check the original action, task and Run against the receipt before completing or archiving."],
  completion_applied: ["Completion took effect · receipt pending", "The original completion record matches. Wait for receipt recovery. Do not repeat completion."],
  completed: ["Completed", "No further completion is needed."],
  cancelled: ["Cancelled", "This task is closed."],
  archived: ["Archived", "This task is closed."],
  unavailable: ["Cannot verify acceptance", "Refresh to check the original record. Do not resubmit."],
};

export const recoveryMessages: Record<Locale, RecoveryMessages> = { "zh-CN": zh, "en-US": en };

export function recoveryText(locale: Locale, state: string) {
  const messages = recoveryMessages[locale];
  return Object.prototype.hasOwnProperty.call(messages, state) ? messages[state as keyof RecoveryMessages] : undefined;
}
