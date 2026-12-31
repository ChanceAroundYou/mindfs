import { appURL } from "./net/base";
import { protectedJSON } from "./net/api";
import type { PendingAskPayload } from "../shared/taskTypes";
import type {
  PendingAskNodeFetch,
  PendingAskNodeItem,
  PendingAskNodeTarget,
} from "../shared/pendingAskTypes";
import {
  answerTaskPendingAsk,
  pendingAskAnswerBody,
  type PendingAskAnswerInput,
  type PendingAskAnswerResult,
} from "./task/pendingAsk";

// 统一待办（S6 C09）：动作审批的全局入口。
//
// GET /api/pending-asks 只返回**当前节点**的待办（包括没有任务、没有源会话的审批），
// 所以跨节点由前端按节点扇出；POST /api/pending-asks/{askId}/answer 与任务端点同 body
// 同响应，但必须显式带 nodeId，否则会静默打到激活节点。

export async function listPendingAsks(nodeId?: string): Promise<PendingAskPayload[]> {
  const data = await protectedJSON<{ pending_asks?: PendingAskPayload[] }>(
    appURL("/api/pending-asks", undefined, nodeId),
  );
  return Array.isArray(data.pending_asks) ? data.pending_asks : [];
}

export async function fetchPendingAsksByNode(
  targets: PendingAskNodeTarget[],
  onNode?: (result: PendingAskNodeFetch) => void,
): Promise<PendingAskNodeFetch[]> {
  return Promise.all(
    (targets || []).map(async (target) => {
      const nodeId = String(target?.id ?? "").trim();
      const nodeName = String(target?.name ?? "").trim() || undefined;
      try {
        const rows = await listPendingAsks(nodeId || undefined);
        const asks: PendingAskNodeItem[] = rows.map((ask) => ({
          ...ask,
          ...(nodeId ? { _nodeId: nodeId } : {}),
          ...(nodeName ? { _nodeName: nodeName } : {}),
        }));
        const result = { nodeId, ...(nodeName ? { nodeName } : {}), ok: true, asks };
        onNode?.(result);
        return result;
      } catch (error) {
        const result = {
          nodeId,
          ...(nodeName ? { nodeName } : {}),
          ok: false,
          asks: [],
          error: error instanceof Error ? error.message : String(error),
        };
        onNode?.(result);
        return result;
      }
    }),
  );
}

export async function answerGlobalPendingAsk(
  ask: PendingAskNodeItem | PendingAskPayload,
  input: PendingAskAnswerInput,
): Promise<PendingAskAnswerResult> {
  const askId = String(ask?.id || "").trim();
  if (!askId) throw new Error("ask id required");
  const rootId = String((ask as PendingAskNodeItem)?.root_id || "").trim();
  const nodeId = String((ask as PendingAskNodeItem)?._nodeId || "").trim() || undefined;
  if (ask.task_id) return answerTaskPendingAsk(rootId, ask.task_id, askId, input, nodeId);
  return protectedJSON<PendingAskAnswerResult>(
    appURL(
      `/api/pending-asks/${encodeURIComponent(askId)}/answer`,
      undefined,
      nodeId,
    ),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(pendingAskAnswerBody(rootId, input)),
    },
  );
}
