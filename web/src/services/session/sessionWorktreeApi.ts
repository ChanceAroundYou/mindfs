import { appURL } from "../net/base";
import { getRootNodeId } from "../net/rootNode";
import { APIError, protectedJSON } from "../net/api";

// 会话「工作区 / worktree」面板的 HTTP 路径。
//
// 与 sessionRepointApi 分开：那条只搬 cwd，这条是完整的 create / repoint / close / merge / delete。
// 读取端点是快照，不发 ETag（respondJSON），protectedJSON 的条件缓存不会介入；
// 动作一律返回动作后的最新快照，前端一次原地刷新，不再补一次 GET。

export type SessionWorktreeOwner = {
  session_key: string;
  name: string;
  running: boolean;
};

export type SessionWorktreeItem = {
  path: string;
  branch?: string;
  head?: string;
  is_main: boolean;
  current_cwd: boolean;
  /** 目录 mtime（RFC3339）。列表排序用；缺失时排最后。 */
  last_active_at?: string;
  owners: SessionWorktreeOwner[];
  owned_by_task: boolean;
  dirty: boolean;
  merged: boolean;
  mergeable: boolean;
  blocked_reason?: string;
};

export type SessionWorktreeState = {
  root_id: string;
  session_key: string;
  work_dir: string;
  runtime_root_path: string;
  cwd_is_worktree: boolean;
  cwd_branch?: string;
  main_checkout?: string;
  repo_ok: boolean;
  can_repoint: boolean;
  running: boolean;
  binding_agent?: string;
  worktrees: SessionWorktreeItem[];
};

export type SessionWorktreeActionInput = {
  action: "create" | "repoint" | "close" | "merge" | "delete";
  branch_mode?: "new" | "existing";
  branch?: string;
  target_path?: string;
  source_path?: string;
  target_branch?: string;
  fast_forward?: boolean;
  force?: boolean;
  delete_branch?: boolean;
  remove_after?: boolean;
  /** delete: 用户输入的分支名（detached 时为目录名），服务端要逐字校验。 */
  confirm?: string;
};

function nodeOf(rootId: string, nodeId?: string): string | undefined {
  return nodeId || getRootNodeId(rootId);
}

export async function fetchSessionWorktree(
  rootId: string,
  sessionKey: string,
  nodeId?: string,
): Promise<SessionWorktreeState> {
  const params = new URLSearchParams({ root: rootId });
  return await protectedJSON<SessionWorktreeState>(
    appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/worktree`, params, nodeOf(rootId, nodeId)),
  );
}

export async function applySessionWorktreeAction(
  rootId: string,
  sessionKey: string,
  body: SessionWorktreeActionInput,
  nodeId?: string,
): Promise<{ state: SessionWorktreeState; repointed: any }> {
  const params = new URLSearchParams({ root: rootId });
  return await protectedJSON<{ state: SessionWorktreeState; repointed: any }>(
    appURL(`/api/sessions/${encodeURIComponent(sessionKey)}/worktree`, params, nodeOf(rootId, nodeId)),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

// 把服务端的可读错误（含合并冲突文件清单）提取成面板要显示的形态。
export function describeWorktreeError(err: unknown): { message: string; files: string[] } {
  if (err instanceof APIError) {
    const payload: any = err.payload || {};
    const message = String(payload.message || payload.error || err.message || "");
    const files = Array.isArray(payload.files) ? payload.files.map(String) : [];
    return { message, files };
  }
  return { message: String((err as Error)?.message || err || ""), files: [] };
}