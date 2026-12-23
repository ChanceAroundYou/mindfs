import { useCallback, useState } from "react";
import type { KanbanTask, PendingAskPayload } from "../../shared/taskTypes";
import { answerTaskPendingAsk, type PendingAskAnswerInput } from "../../services/task/pendingAsk";

export type { PendingAskAnswerInput };

// 任务详情的统一待答入口逻辑（.ts，允许 import services —— 视图 .tsx 不允许）。
//
// 审批、Router 提问、Agent 提问、工具权限确认都是同一批 PendingAsk，回答走同一个
// 端点。UI 层只拿 asks / answerAsk，不再按 HumanGate、RouterAsk、NodeRun 分叉。

export type TaskPendingAsksState = {
  asks: PendingAskPayload[];
  /** 正在提交的 ask id；非空时整组按钮禁用，避免同一张卡投两次。 */
  answeringId: string | null;
  error: string | null;
  answerAsk: (ask: PendingAskPayload, input: PendingAskAnswerInput) => Promise<void>;
};

export function useTaskPendingAsks({
  task,
  rootId,
  nodeId,
}: {
  task: KanbanTask;
  rootId: string;
  nodeId?: string;
}): TaskPendingAsksState {
  const [answeringId, setAnsweringId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const asks = task.pending_asks || [];

  const answerAsk = useCallback(
    async (ask: PendingAskPayload, input: PendingAskAnswerInput) => {
      if (!ask.id || answeringId) throw new Error("Invalid or busy ask");
      setAnsweringId(ask.id);
      setError(null);
      try {
        await answerTaskPendingAsk(rootId, task.id, ask.id, input, nodeId);
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        setError(message);
        throw error;
      } finally {
        setAnsweringId(null);
      }
    },
    [answeringId, rootId, task.id, nodeId],
  );

  return { asks, answeringId, error, answerAsk };
}