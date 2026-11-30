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

export type WorktreePathSegment = { label: string; path: string };

/**
 * 把绝对路径拆成输入框式面包屑的逐级目标。
 *
 * 每段都带累计路径：点 `home` 就从 /home 开始选，点最后一段就从当前目录开始。
 * Windows 盘符单独作为第一段，POSIX 根目录也保留为可点段；末尾斜杠不制造空段。
 */
export function worktreePathSegments(path: string): WorktreePathSegment[] {
  const value = (path || "").trim();
  if (!value) return [];

  const windowsDrive = value.match(/^([A-Za-z]:)[\\/]/);
  if (windowsDrive) {
    const root = `${windowsDrive[1]}\\`;
    const rest = value.slice(2).replace(/\\/g, "/").replace(/\/+$/, "");
    const segments: WorktreePathSegment[] = [{ label: root, path: root }];
    let current = root;
    for (const part of rest.split("/").filter(Boolean)) {
      current = current.endsWith("\\") ? current + part : `${current}\\${part}`;
      segments.push({ label: part, path: current });
    }
    return segments;
  }

  const normalized = value.replace(/\\/g, "/").replace(/\/+/g, "/").replace(/\/+$/, "");
  if (normalized === "") return [{ label: "/", path: "/" }];
  const segments: WorktreePathSegment[] = [];
  let current = "";
  for (const part of normalized.split("/").filter(Boolean)) {
    current = `${current}/${part}`;
    segments.push({ label: part, path: current || "/" });
  }
  return segments;
}

export type WorktreeMergeMode = "clean" | "conflict" | "merged" | "unavailable";

/**
 * 合入按钮的四种语义：能直接快进/合并、有冲突（仍可点，但改成给 agent 的解冲突
 * prompt）、已合入（按钮不再出现）、或不可合并。冲突不能被折叠进 disabled ——
 * 那正是最需要用户处理的状态；已合入也不能继续亮着，否则按钮说的是假话。
 */
export function worktreeMergeMode(item: {
  branch?: string;
  is_main?: boolean;
  merged?: boolean;
  mergeable?: boolean;
  blocked_reason?: string;
}): WorktreeMergeMode {
  if (!item.branch || item.is_main) return "unavailable";
  if (item.merged) return "merged";
  if (item.blocked_reason) return "conflict";
  return item.mergeable ? "clean" : "unavailable";
}

export type WorktreeMergeAction = {
  visible: boolean;
  enabled: boolean;
  reason:
    | "ready"
    | "conflict"
    | "merged"
    | "main"
    | "occupied"
    | "noBranch"
    | "noBinding"
    | "blocked";
};

/**
 * 把工作树状态翻译成按钮行为与禁用原因。前端只负责转述后端派生字段，不猜
 * worktree_active / mergeable；原因集中在这里，UI 才能把「为什么能点/不能点」讲清楚。
 */
export function worktreeMergeAction(
  item: {
    branch?: string;
    is_main?: boolean;
    merged?: boolean;
    mergeable?: boolean;
    blocked_reason?: string;
    owned_by_task?: boolean;
  },
  canRepoint: boolean,
): WorktreeMergeAction {
  if (item.is_main) return { visible: false, enabled: false, reason: "main" };
  const mode = worktreeMergeMode(item);
  if (mode === "merged") return { visible: false, enabled: false, reason: "merged" };
  if (!item.branch) return { visible: true, enabled: false, reason: "noBranch" };
  if (item.owned_by_task) return { visible: true, enabled: false, reason: "occupied" };
  if (!canRepoint && mode !== "conflict") {
    return { visible: true, enabled: false, reason: "noBinding" };
  }
  if (mode === "conflict") return { visible: true, enabled: true, reason: "conflict" };
  if (mode === "clean") return { visible: true, enabled: true, reason: "ready" };
  return { visible: true, enabled: false, reason: "blocked" };
}

/** 占用者里去掉当前会话：面板已经把它的目录画成「当前」，再列一次只是重复。 */
export function otherWorktreeOwners<T extends { session_key: string }>(
  owners: T[] | undefined,
  sessionKey: string,
): T[] {
  if (!owners || owners.length === 0) return [];
  return owners.filter((owner) => owner.session_key !== sessionKey);
}

export type WorktreeStatusTone = "success" | "danger" | "ownership" | "neutral";

export type WorktreeStatus = {
  key: "main" | "detached" | "merged" | "conflict" | "unmerged" | "occupied";
  tone: WorktreeStatusTone;
  dirty?: boolean;
};

type WorktreeStatusInput = {
  branch?: string;
  is_main?: boolean;
  dirty?: boolean;
  merged?: boolean;
  blocked_reason?: string;
  owned_by_task?: boolean;
  owners?: WorktreeOwner[];
};

type WorktreeOwner = { session_key: string; name?: string; running?: boolean };

/** 占用详情：只在用户点开胶囊时展开，胶囊本身不承载长名单。 */
export type WorktreeOccupancy = {
  owners: WorktreeOwner[];
  taskOwned: boolean;
};

/**
 * 计算占用详情；没有其他会话、也没有任务占用时返回 null。
 *
 * 当前会话自己不算占用者：它就在这个目录里工作。
 */
export function worktreeOccupancy(
  item: { owners?: WorktreeOwner[]; owned_by_task?: boolean },
  sessionKey: string,
): WorktreeOccupancy | null {
  const owners = otherWorktreeOwners(item.owners, sessionKey);
  const taskOwned = !!item.owned_by_task;
  if (owners.length === 0 && !taskOwned) return null;
  return { owners, taskOwned };
}

/**
 * 状态胶囊只保留两个正交维度：分支态一枚、占用一枚。
 *
 * 分支态互斥：detached > 已合并 > 冲突 > 未合并；已合并之后不再报冲突——
 * 已经进主线的工作区，合并可行性对它没有意义。有改动并进分支态文本，
 * 当前目录靠列表边框高亮：两者都不再各占一枚胶囊。
 *
 * 占用胶囊只说明「有人占用」，具体名字由 worktreeOccupancy 在点击后给出。
 */
export function worktreeStatuses(item: WorktreeStatusInput, sessionKey: string): WorktreeStatus[] {
  let branchStatus: WorktreeStatus;
  if (item.is_main) {
    // 主 checkout 的 branch 只是主线名，不是「未合并分支」；用独立的胶囊说明身份。
    branchStatus = { key: "main", tone: "neutral" };
  } else if (!item.branch) {
    branchStatus = { key: "detached", tone: "neutral" };
  } else if (item.merged) {
    branchStatus = { key: "merged", tone: "success" };
  } else if (item.blocked_reason) {
    branchStatus = { key: "conflict", tone: "danger" };
  } else {
    branchStatus = { key: "unmerged", tone: "neutral" };
  }
  if (item.dirty) branchStatus.dirty = true;

  const out: WorktreeStatus[] = [branchStatus];
  if (worktreeOccupancy(item, sessionKey)) {
    out.push({ key: "occupied", tone: "ownership" });
  }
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