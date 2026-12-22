import { appURL } from "../net/base";
import { protectedJSON } from "../net/api";
import type { PendingAskPayload } from "../../shared/taskTypes";

// 任务详情里所有「等用户回话」的统一回答入口。
//
// 统一契约（docs/plans/2026-12-19-router-led-lifecycle.md 第十章 10.5）：
// 审批、Router 提问、Agent 提问、工具权限确认都是同一个 Ask，只有来源不同，
// 所以回答只有一个端点、一套动作词表，UI 不再按 HumanGate / RouterAsk /
// NodeRun 分叉。human-gate 审批端点与旧 activity 回答入口都已随统一端点
// 下线（活动流整体退役，S9），不再做任何兜底 —— 别再往里加分支。

export type PendingAskAnswerAction = "approve" | "reject" | "answer";

export type PendingAskAnswerInput = {
  action: PendingAskAnswerAction;
  /** action="answer" 时按问题 id 给答案。 */
  answers?: Record<string, string>;
  /** 附言：只在 approve 时随请求提交；空串必须整键省略，否则时间线上多一条空留言。 */
  note?: string;
};

export type PendingAskAnswerResult = {
  ask?: PendingAskPayload;
};

export function pendingAskAnswerBody(rootId: string, input: PendingAskAnswerInput) {
  const trimmedNote = (input.note || "").trim();
  return {
    root_id: requiredRoot(rootId),
    action: input.action,
    answers: input.answers || {},
    ...(trimmedNote ? { note: trimmedNote } : {}),
  };
}

export async function answerTaskPendingAsk(
  rootId: string,
  taskId: string,
  askId: string,
  input: PendingAskAnswerInput,
  nodeId?: string,
): Promise<PendingAskAnswerResult> {
  return protectedJSON<PendingAskAnswerResult>(
    appURL(
      `/api/tasks/${encodeURIComponent(taskId)}/pending-asks/${encodeURIComponent(askId)}/answer`,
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

function requiredRoot(rootId: string): string {
  const root = String(rootId || "").trim();
  if (!root) throw new Error("root_id required");
  return root;
}