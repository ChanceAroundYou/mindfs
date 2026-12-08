import { appPath, appendQuery } from "../net/base";
import { getRootNodeId } from "../net/rootNode";
import { protectedJSON } from "../net/api";
import type { ActionApproval, ApprovalDecision } from "../../shared/approvalTypes";

export type { ActionApproval, ApprovalDecision, ApprovalStatus } from "../../shared/approvalTypes";

export function listApprovals(
  nodeId?: string,
  rootId?: string,
): Promise<{ approvals: ActionApproval[] }> {
  const target = nodeId || (rootId ? getRootNodeId(rootId) : undefined);
  const query = rootId ? `root=${encodeURIComponent(rootId)}` : "";
  const url = appendQuery(appPath("/api/approvals", target), query);
  return protectedJSON<{ approvals?: ActionApproval[] }>(url).then((data) => ({
    approvals: Array.isArray(data.approvals) ? data.approvals : [],
  }));
}

export function decideApproval(
  id: string,
  decision: ApprovalDecision,
  note?: string,
  nodeId?: string,
): Promise<{ approval: ActionApproval }> {
  const url = appPath(`/api/approvals/${encodeURIComponent(id)}/decide`, nodeId);
  return protectedJSON<{ approval: ActionApproval }>(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ decision, note: note ?? "" }),
  });
}