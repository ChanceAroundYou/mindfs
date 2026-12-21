// 任务 Router 会话转录的取数逻辑：REST 拉取 + WS 增量补拉。
//
// 为什么订阅全局 dispatcher 而不是自开 WebSocket：连接由 SessionConnectionManager
// 按 root 统一管理，面板只是观察者。旧 `task.activity.*` 事件已随活动流退役，
// 这里认四个信号：
//   - `task.updated`（同一任务）—— Router 回合收口、pending_asks 变化都会推它；
//   - `task.message.queued` / `task.message.cancelled`（同一任务）—— 消息入队/取消；
//   - `session.done` / `session.error`（Router 会话 key 命中）—— 转录新增 turn 的直接信号；
//   - `ws.reconnected` —— 断线期间错过的更新靠整表重拉补齐。
import { useCallback, useEffect, useRef, useState } from "react";
import type { SessionServiceEvent } from "../shared/sessionTypes";
import type { RouterTranscript } from "../shared/taskMessages";
import { fetchTaskRouterTranscript } from "../services/task/taskMessages";
import { sessionService } from "../services/session";
import { APIError } from "../services/net/api";

export type TaskTranscriptState = {
  transcript: RouterTranscript | null;
  loading: boolean;
  error: string | null;
  reload: () => Promise<void>;
};

const EMPTY_TRANSCRIPT: RouterTranscript = { session_key: "", model: "", status: "", turns: [] };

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
  const [transcript, setTranscript] = useState<RouterTranscript | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Router 会话 key：session.done 命中它才补拉；首次拉取前为空。
  const sessionKeyRef = useRef("");

  const reload = useCallback(async () => {
    if (!rootId || !taskId || !enabled) {
      setTranscript(null);
      setError(null);
      return;
    }
    setLoading(true);
    try {
      const next = await fetchTaskRouterTranscript(taskId, rootId, {}, nodeId);
      sessionKeyRef.current = next.session_key || "";
      setTranscript(next);
      setError(null);
    } catch (loadError) {
      // 还没有 Router 会话（404）不是错误：任务刚建、留言还没进 Router 时正常。
      if (loadError instanceof APIError && loadError.status === 404) {
        sessionKeyRef.current = "";
        setTranscript(EMPTY_TRANSCRIPT);
        setError(null);
        return;
      }
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally {
      setLoading(false);
    }
  }, [rootId, taskId, nodeId, enabled]);

  useEffect(() => {
    void reload();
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
      if (event.type === "session.done" || event.type === "session.error") {
        const key = sessionKeyRef.current;
        const sessionKey = String(payload.session_key || payload.key || "");
        if (key && sessionKey === key) void reload();
      }
    });
    return unsubscribe;
  }, [rootId, taskId, enabled, reload]);

  return { transcript, loading, error, reload };
}