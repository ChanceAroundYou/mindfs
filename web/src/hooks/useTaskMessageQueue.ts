// 任务留言队列的逻辑层：待消费留言的拉取、取消与「立即执行」。
//
// 「立即执行」复用任务控制面的 RunNow（POST /api/tasks/{id}/run-now）：
// 它派发最早一条排队留言给 Router，与新建任务时勾掉「立即执行」的排队语义一致。
// 取消只允许未消费留言，终态由后端拒绝（409/404），前端把错误原样展示。
import { useCallback, useEffect, useState } from "react";
import type { TaskMessage } from "../shared/taskMessages";
import { orderedTaskMessages } from "../shared/taskMessages";
import {
  cancelTaskMessage,
  listTaskMessages,
} from "../services/task/taskMessages";
import { runTaskNow } from "../services/task/crud";
import { sessionService } from "../services/session";
import type { SessionServiceEvent } from "../shared/sessionTypes";

export type TaskMessageQueueState = {
  messages: TaskMessage[];
  loading: boolean;
  error: string | null;
  /** 正在取消的留言 id；非空时取消按钮禁用。 */
  cancellingId: string | null;
  /** RunNow 进行中。 */
  runningNow: boolean;
  cancelMessage: (message: TaskMessage) => Promise<void>;
  runNow: () => Promise<void>;
  refresh: () => Promise<void>;
};

export function useTaskMessageQueue({
  rootId,
  taskId,
  nodeId,
  enabled = true,
}: {
  rootId: string;
  taskId: string;
  nodeId?: string;
  enabled?: boolean;
}): TaskMessageQueueState {
  const [messages, setMessages] = useState<TaskMessage[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [cancellingId, setCancellingId] = useState<string | null>(null);
  const [runningNow, setRunningNow] = useState(false);

  const refresh = useCallback(async () => {
    if (!rootId || !taskId || !enabled) {
      setMessages([]);
      setError(null);
      return;
    }
    setLoading(true);
    try {
      const next = await listTaskMessages(taskId, rootId, nodeId);
      setMessages(orderedTaskMessages(next));
      setError(null);
    } catch (loadError) {
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally {
      setLoading(false);
    }
  }, [rootId, taskId, nodeId, enabled]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // 队列变化（新留言入队、RunNow 派发、pending_asks 收口）有 task.updated 与
  // task.message.* 两类推送；断线重连后整表补拉。与 useTaskTranscript 同一组信号，
  // 各拉各的表。
  useEffect(() => {
    if (!rootId || !taskId || !enabled) return undefined;
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event: SessionServiceEvent) => {
      if (event.type === "ws.reconnected") {
        void refresh();
        return;
      }
      const payload = (event.payload || {}) as Record<string, unknown>;
      if (event.type === "task.message.queued" || event.type === "task.message.cancelled") {
        if (payload.task_id === taskId) void refresh();
        return;
      }
      if (event.type !== "task.updated") return;
      const task = payload.task as { id?: string } | undefined;
      if (typeof task?.id === "string" && task.id === taskId) void refresh();
    });
    return unsubscribe;
  }, [rootId, taskId, enabled, refresh]);

  const cancelMessage = useCallback(
    async (message: TaskMessage) => {
      if (!message?.id || cancellingId) return;
      setCancellingId(message.id);
      setError(null);
      try {
        await cancelTaskMessage(taskId, rootId, message.id, nodeId);
        setMessages((prev) => prev.filter((item) => item.id !== message.id));
      } catch (cancelError) {
        setError(cancelError instanceof Error ? cancelError.message : String(cancelError));
        throw cancelError;
      } finally {
        setCancellingId(null);
      }
    },
    [cancellingId, taskId, rootId, nodeId],
  );

  const runNow = useCallback(async () => {
    if (runningNow) return;
    setRunningNow(true);
    setError(null);
    try {
      await runTaskNow(rootId, taskId, nodeId);
      await refresh();
    } catch (runError) {
      setError(runError instanceof Error ? runError.message : String(runError));
      throw runError;
    } finally {
      setRunningNow(false);
    }
  }, [runningNow, rootId, taskId, nodeId, refresh]);

  return { messages, loading, error, cancellingId, runningNow, cancelMessage, runNow, refresh };
}