package kanban

import (
	"context"
	"fmt"
	"os"
	"strings"

	"mindfs/server/internal/gitview"
)

// WorktreeFinishFacts 是从 Git 事实与工作区注册表读出的收尾状态。
// 只读：不合并、不删除目录、不改任务或注册表。
type WorktreeFinishFacts struct {
	Applicable  bool
	Finished    bool
	Reason      string
	Uncommitted []string
	Conflicts   []string
}

type worktreeFinishTarget struct {
	path   string
	branch string
}

// inspectWorktreeFinishFacts 核对任务是否已经没有待收尾的 worktree 工作。
// 业务节点已经完成时，收尾基础设施失败不能改写业务结果；同样，没有 Git 事实
// 支撑时也不能把未收尾的工作区判成已完成。
func (s *Service) inspectWorktreeFinishFacts(ctx context.Context, store *TaskStore, task Task) (WorktreeFinishFacts, error) {
	var facts WorktreeFinishFacts
	if !task.CreateWorktree {
		facts.Finished = true
		facts.Reason = "任务未使用 worktree"
		return facts, nil
	}
	facts.Applicable = true
	if store == nil {
		return facts, fmt.Errorf("task store required")
	}
	entries, err := store.ListActiveWorktreeEntries(ctx, task.ID)
	if err != nil {
		return facts, fmt.Errorf("读取工作区注册表失败: %w", err)
	}
	targets := mergeWorktreeTargets(task, entries)
	if len(targets) == 0 {
		// E09：任务勾了 worktree 但从未建出来，或归属已清空且注册表无活动项。
		// 不伪造合并，也不要求目录存在。
		facts.Finished = true
		facts.Reason = "没有待收尾的 worktree"
		return facts, nil
	}
	mainDir, err := s.taskWorktreeMainDir(ctx, task.RootID)
	if err != nil {
		facts.Reason = "无法确认主仓库位置，不能核对 worktree 收尾事实：" + err.Error()
		return facts, nil
	}
	branches, err := gitview.ListBranches(ctx, mainDir)
	if err != nil {
		facts.Reason = "无法读取 Git 分支事实：" + err.Error()
		return facts, nil
	}
	exists := make(map[string]bool, len(branches.Branches))
	for _, item := range branches.Branches {
		exists[strings.TrimSpace(item.Name)] = true
	}

	var reasons []string
	for _, target := range targets {
		reason, uncommitted, conflicts := inspectWorktreeFinishTarget(ctx, mainDir, target, exists)
		if len(uncommitted) > 0 {
			facts.Uncommitted = append(facts.Uncommitted, uncommitted...)
		}
		if len(conflicts) > 0 {
			facts.Conflicts = append(facts.Conflicts, conflicts...)
		}
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if len(reasons) > 0 {
		facts.Reason = strings.Join(reasons, "；")
		return facts, nil
	}
	facts.Finished = true
	facts.Reason = "worktree 工作已经收尾"
	return facts, nil
}

// resolveTaskWorktreeTarget 选出收尾实际要处理的 worktree 路径与分支。
// 任务字段优先，但目录已经不在而注册表里仍有可用活动项时（E08 路径变化/重建后
// 绑定落后），以注册表为准，避免把仍可收尾的树误报成「没有 worktree」。
func resolveTaskWorktreeTarget(ctx context.Context, store *TaskStore, task Task) (string, string, []WorktreeEntry, error) {
	entries, err := store.ListActiveWorktreeEntries(ctx, task.ID)
	if err != nil {
		return "", "", nil, fmt.Errorf("读取工作区注册表失败: %w", err)
	}
	taskPath := strings.TrimSpace(task.WorktreePath)
	taskBranch := strings.TrimSpace(task.WorktreeBranch)
	if taskPath != "" && worktreeDirUsable(taskPath) {
		if taskBranch == "" {
			for _, entry := range entries {
				if strings.TrimSpace(entry.Path) == taskPath && strings.TrimSpace(entry.Branch) != "" {
					taskBranch = strings.TrimSpace(entry.Branch)
					break
				}
			}
		}
		if taskBranch == "" {
			taskBranch = worktreeDirName(taskPath)
		}
		return taskPath, taskBranch, entries, nil
	}
	usableMatch := ""
	usableMatchBranch := ""
	usableAny := ""
	usableAnyBranch := ""
	registryFallback := ""
	registryFallbackBranch := ""
	for _, entry := range entries {
		entryPath := strings.TrimSpace(entry.Path)
		if entryPath == "" {
			continue
		}
		entryBranch := strings.TrimSpace(entry.Branch)
		if entryBranch == "" {
			entryBranch = worktreeDirName(entryPath)
		}
		if registryFallback == "" {
			registryFallback, registryFallbackBranch = entryPath, entryBranch
		}
		if !worktreeDirUsable(entryPath) {
			continue
		}
		if usableAny == "" {
			usableAny, usableAnyBranch = entryPath, entryBranch
		}
		if taskBranch == "" || entryBranch == taskBranch || taskBranch == worktreeDirName(entryPath) {
			usableMatch, usableMatchBranch = entryPath, entryBranch
			break
		}
	}
	if usableMatch != "" {
		return usableMatch, usableMatchBranch, entries, nil
	}
	if usableAny != "" {
		return usableAny, usableAnyBranch, entries, nil
	}
	if taskPath != "" {
		if taskBranch == "" {
			taskBranch = worktreeDirName(taskPath)
		}
		return taskPath, taskBranch, entries, nil
	}
	if registryFallback != "" {
		return registryFallback, registryFallbackBranch, entries, nil
	}
	return "", taskBranch, entries, nil
}

// adoptResolvedWorktreeBinding 把注册表里找到的新路径写回任务，修复字段落后于
// 磁盘/注册表时后续收尾与界面仍读旧路径的问题。已有可用路径不覆盖。
func adoptResolvedWorktreeBinding(ctx context.Context, store *TaskStore, task *Task, path, branch string) error {
	path = strings.TrimSpace(path)
	if path == "" || task == nil {
		return nil
	}
	oldPath := strings.TrimSpace(task.WorktreePath)
	if oldPath == path {
		return nil
	}
	if oldPath != "" && worktreeDirUsable(oldPath) {
		return nil
	}
	task.WorktreePath = path
	if strings.TrimSpace(branch) != "" {
		task.WorktreeBranch = strings.TrimSpace(branch)
	}
	if strings.TrimSpace(task.WorktreeRootID) == "" {
		task.WorktreeRootID = task.RootID
	}
	return store.SetWorktreeRefsAndTask(ctx, *task)
}

func mergeWorktreeTargets(task Task, entries []WorktreeEntry) []worktreeFinishTarget {
	var out []worktreeFinishTarget
	seen := map[string]bool{}
	add := func(path, branch string) {
		path = strings.TrimSpace(path)
		branch = strings.TrimSpace(branch)
		if path == "" && branch == "" {
			return
		}
		key := path + "\x00" + branch
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, worktreeFinishTarget{path: path, branch: branch})
	}
	add(task.WorktreePath, task.WorktreeBranch)
	for _, entry := range entries {
		add(entry.Path, entry.Branch)
	}
	return out
}

func inspectWorktreeFinishTarget(ctx context.Context, mainDir string, target worktreeFinishTarget, branches map[string]bool) (string, []string, []string) {
	path := target.path
	branch := target.branch
	if branch == "" && path != "" {
		branch = worktreeDirName(path)
	}
	registered := false
	if path != "" {
		if _, err := os.Stat(path); err == nil {
			binding, inspectErr := gitview.InspectWorktree(ctx, mainDir, path)
			if inspectErr != nil {
				return "读不到 worktree 的 Git 状态（" + path + "）：" + inspectErr.Error(), nil, nil
			}
			registered = binding.Registered
			if registered {
				actual := strings.TrimSpace(binding.Branch)
				if actual == "" {
					return "worktree 处于分离头指针状态，无法判断是否已收尾：" + path, nil, nil
				}
				if branch != "" && actual != branch && branch != worktreeDirName(path) {
					return fmt.Sprintf("worktree %s 挂在 %s，不是任务记的 %s", path, actual, branch), nil, nil
				}
				branch = actual
				blockers, blockerErr := gitview.ClassifyWorktreeRemoveBlockers(ctx, path)
				if blockerErr != nil {
					return "无法读取 worktree 未提交内容：" + blockerErr.Error(), nil, nil
				}
				if len(blockers.UserChanges) > 0 {
					return "worktree 存在未提交内容：" + strings.Join(blockers.UserChanges, "、"), blockers.UserChanges, nil
				}
			}
		} else if !os.IsNotExist(err) {
			return "无法检查 worktree 目录：" + err.Error(), nil, nil
		}
	}
	if branch == "" {
		if registered {
			return "worktree 缺少可核对的分支信息", nil, nil
		}
		return "", nil, nil
	}
	if !branches[branch] {
		if registered {
			return "worktree 仍登记在 Git，但分支不存在：" + branch, nil, nil
		}
		// 分支已经删掉且没有残留登记，视为已收尾（幂等）。
		return "", nil, nil
	}
	merged, err := gitview.BranchMergedInto(ctx, mainDir, branch, "main")
	if err != nil {
		return "无法判断分支是否已合并：" + err.Error(), nil, nil
	}
	if merged {
		return "", nil, nil
	}
	feasibility, err := gitview.CanMergeCleanly(ctx, mainDir, branch, "main")
	if err != nil {
		return "无法判断合并条件：" + err.Error(), nil, nil
	}
	if !feasibility.Clean {
		reason := strings.TrimSpace(feasibility.Reason)
		if reason == "" {
			reason = "合并会冲突"
		}
		detail := "分支 " + branch + " 尚未合并：" + reason
		if len(feasibility.Files) > 0 {
			detail += "（" + strings.Join(feasibility.Files, "、") + "）"
		}
		return detail, nil, feasibility.Files
	}
	return "分支 " + branch + " 尚未合并到 main", nil, nil
}
