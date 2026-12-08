import { isPersistedSeq } from "../../services/session";
import { savePrompt } from "../../services/prompts";
import { decideApproval } from "../../services/approvals/approvalApi";

export function useSessionViewerTimelineActions() {
  return { isPersistedSeq, savePrompt, decideApproval };
}