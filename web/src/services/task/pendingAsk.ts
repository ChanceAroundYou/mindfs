import { appURL } from "../net/base";
import { APIError, protectedJSON } from "../net/api";
import type { PendingAskPayload } from "../../shared/taskTypes";

// 任务详情里所有「等用户回话」的统一回答入口。
//
// 统一契约（docs/plans/2026-12-19-router-led-lifecycle.md 第十章 10.5）：
// 审批、Router 提问、Agent 提问、工具权限确认都是同一个 Ask，只有来源不同，
// 所以回答只有一个端点、一套动作词表，UI 不再按 HumanGate / RouterAsk /
// NodeRun 分叉。旧端点（/human-gate、/activities/{id}/answer）只在统一路由
// 还没部署时兜底，见 answerTaskPendingAsk 的 404 分支 —— 别再往里加分支。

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

export async function answerTaskPendingAsk(
  rootId: string,
  taskId: string,
  askId: string,
  input: PendingAskAnswerInput,
  nodeId?: string,
): Promise<PendingAskAnswerResult> {
  const trimmedNote = (input.note || "").trim();
  try {
    return await protectedJSON<PendingAskAnswerResult>(
      appURL(
        `/api/tasks/${encodeURIComponent(taskId)}/pending-asks/${encodeURIComponent(askId)}/answer`,
        undefined,
        nodeId,
      ),
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          root_id: requiredRoot(rootId),
          action: input.action,
          answers: input.answers || {},
          ...(trimmedNote ? { note: trimmedNote } : {}),
        }),
      },
    );
  } catch (error) {
    if (!isPendingAskRouteMissing(error)) throw error;
    return answerTaskPendingAskLegacy(rootId, taskId, askId, input, trimmedNote, nodeId);
  }
}

/**
 * 统一路由还没部署时的过渡路径：只认 404，其它状态原样抛出。
 *
 * 这里的 404 不代表「任务没了」——`handleAccountGone` 只在 error code 以
 * `unknown_user` 开头时才动登录态，路由未挂载不会命中它。
 */
export function isPendingAskRouteMissing(error: unknown): boolean {
  return error instanceof APIError && error.status === 404;
}

async function answerTaskPendingAskLegacy(
  rootId: string,
  taskId: string,
  askId: string,
  input: PendingAskAnswerInput,
  trimmedNote: string,
  nodeId?: string,
): Promise<PendingAskAnswerResult> {
  if (input.action === "answer") {
    // 提问答案的旧入口按 activity id 收口：ask_id 就是那张卡的 id。
    await protectedJSON<unknown>(
      appURL(`/api/tasks/${encodeURIComponent(taskId)}/activities/${encodeURIComponent(askId)}/answer`, undefined, nodeId),
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ root_id: requiredRoot(rootId), answers: input.answers || {} }),
      },
    );
    return {};
  }
  // 审批的旧入口是节点上的 human-gate：ask_id 承载 workflow 节点 id。
  await protectedJSON<unknown>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/human-gate`, undefined, nodeId),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        root_id: requiredRoot(rootId),
        node_id: askId,
        decision: input.action === "approve" ? "approve" : "reject",
        ...(trimmedNote ? { note: trimmedNote } : {}),
      }),
    },
  );
  return {};
}

function requiredRoot(rootId: string): string {
  const root = String(rootId || "").trim();
  if (!root) throw new Error("root_id required");
  return root;
}