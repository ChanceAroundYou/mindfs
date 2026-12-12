import type { FetchExternalSessionsOptions, Session } from "./sessionTypes";
import { getRootNodeId } from "../net/rootNode";
import { appURL } from "../net/base";
import { protectedJSON } from "../net/api";

/**
 * 导入外部会话是**长任务**：转录可达上百 MB（pc-win 实测 codex rollout 105MB / 160MB），
 * 服务端要整份解析再逐条写 SQLite，耗时随转录大小走。不能套 net/api.ts 那个给扇出**读**
 * 用的 10 秒节点存活 deadline —— 客户端会在服务端还在干活时先判失败，弹出会自动消失的
 * `session.import_failed`；用户再点一次就多出一个同名会话。abort 还有第二重后果：连接一断，
 * 服务端的请求 context 就被取消，块流从此写不进去（行照写），会话进了列表却只有行没有正文
 * —— 机制见 G-Q 的「空壳行」。
 * 自带 signal 即走 withRequestDeadline 的逃生口，30 分钟只给「节点真挂了」一个上界。
 * 完整因果见 docs/upstream-customizations.yaml 的 G-J。
 */
const IMPORT_REQUEST_TIMEOUT_MS = 30 * 60 * 1000;

export async function fetchExternalSessions(
  rootId: string,
  agent: string,
  options?: FetchExternalSessionsOptions & { nodeId?: string },
): Promise<Session[]> {
  if (!rootId || !agent) {
    return [];
  }
  (options as any).nodeId = (options as any)?.nodeId || getRootNodeId(rootId);
  const params = new URLSearchParams({ root: rootId, agent });
  if (options?.beforeTime) {
    params.set("before_time", options.beforeTime);
  }
  if (options?.afterTime) {
    params.set("after_time", options.afterTime);
  }
  if (options?.filterBound) {
    params.set("filter_bound", "true");
  }
  if (typeof options?.limit === "number" && options.limit > 0) {
    params.set("limit", String(options.limit));
  }
  const data = await protectedJSON<any[]>(appURL("/api/sessions/external", params, (options as any)?.nodeId));
  return Array.isArray(data) ? data : [];
}

export async function importExternalSession(
  rootId: string,
  agent: string,
  agentSessionId: string,
  nodeId?: string,
): Promise<{ session_key: string } | null> {
  try {
    nodeId = nodeId || getRootNodeId(rootId);
    return await protectedJSON<{ session_key: string }>(appURL("/api/sessions/import", undefined, nodeId), {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      // 见 IMPORT_REQUEST_TIMEOUT_MS：导入是长任务，不能吃 10 秒的节点存活 deadline。
      signal: AbortSignal.timeout(IMPORT_REQUEST_TIMEOUT_MS),
      body: JSON.stringify({
        root_id: rootId,
        agent,
        agent_session_id: agentSessionId,
      }),
    });
  } catch (err) {
    console.error("[Session] Failed to import external session:", err);
    return null;
  }
}

export async function importExternalSessionsBatch(
  rootId: string,
  agent: string,
  agentSessionIds: string[],
  nodeId?: string,
): Promise<{
  items: Array<{
    agent_session_id: string;
    session_key?: string;
    imported_count?: number;
    success: boolean;
    error?: string;
    error_code?: string;
    error_detail?: string;
    error_path?: string;
    error_operation?: string;
  }>;
} | null> {
  try {
    nodeId = nodeId || getRootNodeId(rootId);
    return await protectedJSON(appURL("/api/sessions/import/batch", undefined, nodeId), {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      // 见 IMPORT_REQUEST_TIMEOUT_MS：串行导入 N 个会话，10 秒必然不够。
      signal: AbortSignal.timeout(IMPORT_REQUEST_TIMEOUT_MS),
      body: JSON.stringify({
        root_id: rootId,
        agent,
        agent_session_ids: agentSessionIds,
      }),
    });
  } catch (err) {
    console.error("[Session] Failed to import external sessions:", err);
    return null;
  }
}
