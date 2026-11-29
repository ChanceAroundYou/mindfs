// 工作区面板里可以单独验证的展示规则。组件只管渲染，口径集中在这里。

export type WorktreeHint = "running" | "noBinding" | "notGit" | null;

type HintState = { running?: boolean; can_repoint?: boolean; repo_ok?: boolean };

/**
 * 只报当前真实成立的阻塞，最多一条。
 *
 * 加载中 state 还是 null，此时 can_repoint 未知：不能说「会话还没启动」，
 * 那句话是假的，而且数据一到就消失。
 */
export function worktreeHint(state: HintState | null, running: boolean): WorktreeHint {
  if (running || state?.running) return "running";
  if (!state) return null;
  if (!state.repo_ok) return "notGit";
  if (!state.can_repoint) return "noBinding";
  return null;
}

/** 占用者里去掉当前会话：面板已经把它的目录画成「当前」，再列一次只是重复。 */
export function otherWorktreeOwners<T extends { session_key: string }>(
  owners: T[] | undefined,
  sessionKey: string,
): T[] {
  if (!owners || owners.length === 0) return [];
  return owners.filter((owner) => owner.session_key !== sessionKey);
}

export type WorktreeStatusTone = "info" | "success" | "warning" | "danger" | "ownership" | "neutral";

export type WorktreeStatus = {
  key: "current" | "main" | "detached" | "merged" | "conflict" | "unmerged" | "dirty" | "occupied" | "task";
  tone: WorktreeStatusTone;
  params?: { names: string };
};

type WorktreeStatusInput = {
  branch?: string;
  is_main?: boolean;
  current_cwd?: boolean;
  dirty?: boolean;
  merged?: boolean;
  blocked_reason?: string;
  owned_by_task?: boolean;
  owners?: { session_key: string; name?: string }[];
};

/**
 * 每个 worktree 至少给出一枚状态胶囊，并且只在「路径下方、按钮上方」渲染。
 *
 * 分支态是互斥的：detached > 已合并 > 冲突 > 未合并。已合并之后不再报冲突——
 * 已经进主线的工作区，合并可行性对它没有意义，两个胶囊并排只会自相矛盾。
 */
export function worktreeStatuses(item: WorktreeStatusInput, sessionKey: string): WorktreeStatus[] {
  const out: WorktreeStatus[] = [];
  if (item.current_cwd) out.push({ key: "current", tone: "info" });

  if (item.is_main) {
    // 主 checkout 的 branch 只是主线名，不是「未合并分支」；用独立的胶囊说明身份。
    out.push({ key: "main", tone: "neutral" });
  } else if (!item.branch) {
    out.push({ key: "detached", tone: "neutral" });
  } else if (item.merged) {
    out.push({ key: "merged", tone: "success" });
  } else if (item.blocked_reason) {
    out.push({ key: "conflict", tone: "danger" });
  } else {
    out.push({ key: "unmerged", tone: "neutral" });
  }

  if (item.dirty) out.push({ key: "dirty", tone: "warning" });

  const others = otherWorktreeOwners(item.owners, sessionKey);
  if (others.length > 0) {
    out.push({
      key: "occupied",
      tone: "ownership",
      params: { names: others.map((owner) => owner.name || owner.session_key).join("、") },
    });
  }
  if (item.owned_by_task) out.push({ key: "task", tone: "ownership" });
  return out;
}

type WorktreeSortInput = {
  path: string;
  is_main: boolean;
  current_cwd: boolean;
  last_active_at?: string;
};

/**
 * 工作树列表的展示顺序：主 checkout 固定第一，当前所在目录第二（主 checkout 就是
 * 当前时不重复），其余按目录最后活跃时间倒序。时间缺失排最后，再按路径稳定排序。
 * 不改入参，排序规则因此可以单独验证。
 */
export function sortWorktreeItems<T extends WorktreeSortInput>(items: T[]): T[] {
  const timeOf = (item: T): number => {
    const parsed = Date.parse(item.last_active_at || "");
    return Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
  };
  return [...items].sort((a, b) => {
    if (a.is_main !== b.is_main) return a.is_main ? -1 : 1;
    if (a.current_cwd !== b.current_cwd) return a.current_cwd ? -1 : 1;
    const ta = timeOf(a);
    const tb = timeOf(b);
    if (ta !== tb) return tb > ta ? 1 : -1;
    return a.path.localeCompare(b.path);
  });
}