// 只订阅任务事件，不依赖调度会话的结束或转录。
import { useCallback, useEffect, useRef, useState } from "react";
import type { SessionServiceEvent } from "../shared/sessionTypes";
import type { TaskConversation } from "../shared/taskMessages";
import { fetchTaskConversation } from "../services/task/taskMessages";
import { sessionService } from "../services/session";
import { APIError } from "../services/net/api";

export type TaskTranscriptState = {
  transcript: TaskConversation | null;
  loading: boolean;
  error: string | null;
  reload: () => Promise<void>;
};

const EMPTY_TRANSCRIPT: TaskConversation = { turns: [] };

export function useTaskTranscript({
  rootId,
  taskId,
  nodeId,
  enabled = true,
}: {
  rootId: string;
  taskId: string;
  nodeId?: string;
  enabled?: boolean;
}): TaskTranscriptState {
  const [transcript, setTranscript] = useState<TaskConversation | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const request = useRef(0);

  const reload = useCallback(async () => {
    const current = ++request.current;
    if (!rootId || !taskId || !enabled) {
      setTranscript(null);
      setError(null);
      return;
    }
    setLoading(true);
    try {
      const next = await fetchTaskConversation(taskId, rootId, {}, nodeId);
      if (current !== request.current) return;
      setTranscript(next);
      setError(null);
    } catch (loadError) {
      if (current !== request.current) return;
      if (loadError instanceof APIError && loadError.status === 404) {

        setTranscript(EMPTY_TRANSCRIPT);
        setError(null);
        return;
      }
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally {
      if (current === request.current) setLoading(false);
    }
  }, [rootId, taskId, nodeId, enabled]);

  useEffect(() => {
    setTranscript(null);
    void reload();
    return () => { request.current++; };
  }, [reload]);

  useEffect(() => {
    if (!rootId || !taskId || !enabled) return undefined;
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event: SessionServiceEvent) => {
      if (event.type === "ws.reconnected") {
        void reload();
        return;
      }
      const payload = (event.payload || {}) as Record<string, unknown>;
      if (event.type === "task.message.queued" || event.type === "task.message.cancelled") {
        if (payload.task_id === taskId) void reload();
        return;
      }
      if (event.type === "task.updated") {
        const task = payload.task as { id?: string } | undefined;
        if (typeof task?.id === "string" && task.id === taskId) void reload();
        return;
      }
      if (event.type === "task.router.decision" && payload.task_id === taskId && payload.root_id === rootId) {
        void reload();
      }
    });
    return unsubscribe;
  }, [rootId, taskId, enabled, reload]);

  return { transcript, loading, error, reload };
}