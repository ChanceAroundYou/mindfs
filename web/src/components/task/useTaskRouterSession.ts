import { useEffect, useState } from "react";
import { fetchRouterSession, type RouterSessionSummary } from "../../services/task/routerDecisions";

// 任务对应 Router 会话的取数逻辑（.ts，允许 import services）。
//
// 按钮要不要可点取决于「这个任务有没有 Router 会话」。按 key 读会话不受列表过滤
// 影响 —— 过滤只发生在列表查询里；所以这里只取 key，跳转仍走普通会话视图。
// 请求失败按「没有会话」处理：按钮置灰比弹错误更贴近真实用途。
export type TaskRouterSessionState = {
  session: RouterSessionSummary | null;
  loading: boolean;
};

export function useTaskRouterSession(
  rootId: string,
  taskId: string,
  nodeId?: string,
  refreshKey?: string,
): TaskRouterSessionState {
  const [session, setSession] = useState<RouterSessionSummary | null>(null);
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (!rootId || !taskId) {
      setSession(null);
      setLoading(false);
      return undefined;
    }
    let cancelled = false;
    setLoading(true);
    fetchRouterSession(rootId, taskId, nodeId)
      .then((next) => {
        if (!cancelled) setSession(next);
      })
      .catch(() => {
        if (!cancelled) setSession(null);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [rootId, taskId, nodeId, refreshKey]);

  return { session, loading };
}