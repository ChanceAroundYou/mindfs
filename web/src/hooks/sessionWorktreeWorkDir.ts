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
  // 空串只代表「没有显式 cwd」，不等于主 checkout：服务端还会看会话是否仍绑着活的
  // linked worktree（session.RuntimeRootPath）。空串时不动快照，交给紧接着的整份重拉
  // 定口径 —— 否则普通聊天会话会先被画成主 checkout，再跳回工作树。
  if (path === "" || state.runtime_root_path === path) return state;
  return {
    ...state,
    runtime_root_path: path,
    // 进入新目录的分支要等服务端重拉，不能凭路径猜。
  };
}