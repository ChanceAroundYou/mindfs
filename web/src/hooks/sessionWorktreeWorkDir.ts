// 外部 repoint（另一个客户端 / 看板）只会经 WS session.meta.updated 推进快照里的
// work_dir。面板打开期间先把已知的新值并进当前快照，再整份重拉：分支 / dirty / 占用者
// 仍以服务端结果为准，这里只负责别让面板停在旧目录上。
import type { SessionWorktreeState } from "../services/session/sessionWorktreeApi";

export function mergeWorkDirIntoState(
  state: SessionWorktreeState | null,
  workDir?: string,
): SessionWorktreeState | null {
  if (!state) return state;
  const path = (workDir || "").trim();
  // 空串 = 主 checkout，与服务端 session.RuntimeRootPath 同口径；
  // 展示层用 `runtime_root_path || main_checkout` 回落。
  const unchanged = path === "" ? state.runtime_root_path === "" && !state.cwd_is_worktree : state.runtime_root_path === path;
  if (unchanged) return state;
  return {
    ...state,
    runtime_root_path: path,
    // 离开 worktree 时立刻摘掉旧分支标记；进入新目录的分支要等服务端重拉。
    ...(path === "" ? { cwd_is_worktree: false, cwd_branch: undefined } : {}),
  };
}