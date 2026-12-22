package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/gitview"
)

// ── WP-04 多 worktree：按 RunflowNode 归属创建/关闭（registry 化）────────────────
//
// 命名：spec 说「节点可声明需要独立 worktree 时自动创建」，RunflowNode 是 WP-05 才
// 落地的执行行（目前不存在）。这里的参数名用 RunflowNodeID，但**类型仍是 string**：
// WP-05 接入时只传 RunflowNode.ID 进来，不改本节签名。空 RunflowNodeID = legacy/stage
// 归属（等价于 ensureTaskWorktree 的主 worktree）。
//
// 生命周期：EnsureNodeWorktree 建树 + 注册（state=active）；CloseNodeWorktree
// 按归属关闭（默认只做状态翻转 + 可选拆目录，合并由 service_worktree_merge.go
// 的 AutoMergeWorktree 在关闭前完成）；幂等可重复调。
//
// 与单 worktree 的关系：ensureTaskWorktree（上文）仍是 legacy 主路径，本节是
// 加法 —— 主 worktree 也双写进 registry（node_run_id 空），这样 registry 是
// 超集、关闭/合并逻辑只走一处。存量任务（registry 为空）走 legacy 路径，行为不变。

// EnsureNodeWorktreeInput 是一次「节点声明独立 worktree」的请求。
type EnsureNodeWorktreeInput struct {
	RootID        string
	TaskID        string
	RunflowNodeID string // 空 = legacy/stage 归属（主 worktree 语义）
	// Branch 是这个 worktree 的分支；空 → 按任务的 WorktreeBranch 规则（new 时用目录名）。
	Branch string
	// BranchMode "new"（默认）或 "existing"（认领已检出分支，语义同 ensureTaskWorktree）。
	BranchMode string
	// Name 是目录名；空 → renderWorktreeName（task-N）。
	Name string
	// WorktreeID 显式身份；空 → Branch（分支天然是身份）。
	WorktreeID string
	// IntegrationBranch 是这棵树最终要并回的集成分支（自动合并用，见 service_worktree_merge.go）。
	// 这里只记录意图，不合并；空 → "main"（与 gitview.MergeBranch 默认一致）。
	// 非空且 branchMode=new 时，新分支**从它的 tip 切出来**（不是主 checkout HEAD）：
	// 任务树存在时节点树才能接上任务树里已有的活，w2 → w1 → main 每一段都从上一段顶端长出来。
	IntegrationBranch string
	// CreateWorktree 显式关掉时直接返回错误（调用方声明了 worktree 但任务没开）。
	// 空任务 CreateWorktree=false 时，本方法仍可建（节点级显式声明优先于任务级开关）。
}

// ensureRegistry 双写 helper：best-effort 注册主 worktree 进 registry。
// 失败**不**回滚 ensureTaskWorktree 的 legacy 写入：legacy 列仍是真相源，
// registry 漏一行只影响多 worktree 视图，不影响单 worktree 收尾。调用方应在
// DB 层面有感知（这里记日志由调用方决定，本函数静默吞掉以保持 legacy 零回归）。
func (s *Service) registerPrimaryWorktree(ctx context.Context, store *TaskStore, task Task) {
	branch := strings.TrimSpace(task.WorktreeBranch)
	if branch == "" {
		branch = worktreeDirName(task.WorktreePath)
	}
	_, _ = store.UpsertWorktreeEntry(ctx, WorktreeEntry{
		TaskID: task.ID, WorktreeID: branch, Branch: branch,
		Path: task.WorktreePath, RootID: task.WorktreeRootID,
		RunflowNodeID: "", State: WorktreeStateActive,
	})
}

// ErrWorktreeNeedsUser marks a worktree that cannot be reopened automatically
// (merge conflict awaiting a human). Callers map it to waiting_user, not a
// generic execution failure.
var ErrWorktreeNeedsUser = errors.New("worktree needs user intervention")

// registerNodeWorktree 写 registry：node-owned（RunflowNodeID 非空）必须走
// ClaimWorktreeEntry，它会拒绝覆盖另一个活动 owner；legacy/stage 归属仍是
// Upsert（主 worktree 的既有语义不变）。
func (s *Service) registerNodeWorktree(ctx context.Context, store *TaskStore, entry WorktreeEntry) (WorktreeEntry, error) {
	if strings.TrimSpace(entry.RunflowNodeID) == "" {
		return store.UpsertWorktreeEntry(ctx, entry)
	}
	return store.ClaimWorktreeEntry(ctx, entry)
}

// EnsureNodeWorktree 按 RunflowNode 归属创建（或认领/复用）一棵独立 worktree，
// 并注册进 task_worktrees（state=active）。幂等：同一 (task, RunflowNode) 已有
// active 行且目录可用时直接返回现有行，不新建。
//
// 「自动创建」在什么时机触发：由 WP-05 workflow engine 在节点启动时调用；
// legacy 路径（StageRun）继续走 ensureTaskWorktree。本方法不依赖 RunflowNode 行
// 已存在：归属只记 node_run_id 字符串，WP-05 落地前传 stage_run_id 也可。
func (s *Service) EnsureNodeWorktree(ctx context.Context, in EnsureNodeWorktreeInput) (WorktreeEntry, error) {
	store, task, err := s.loadForMove(ctx, strings.TrimSpace(in.RootID), strings.TrimSpace(in.TaskID))
	if err != nil {
		return WorktreeEntry{}, err
	}
	if s.Runner == nil {
		return WorktreeEntry{}, errors.New("task runner not configured")
	}
	runflowNodeID := strings.TrimSpace(in.RunflowNodeID)
	// 幂等：已有 active 行（按 RunflowNode 归属）且目录可用 → 返回。
	if runflowNodeID != "" {
		if e, err := store.FindWorktreeEntryByRunflowNode(ctx, task.ID, runflowNodeID); err == nil {
			if e.State == WorktreeStateActive && worktreeDirUsable(e.Path) {
				return e, nil
			}
			if e.State == WorktreeStateNeedsUser {
				return WorktreeEntry{}, fmt.Errorf("%w: worktree %s 处于 needs_user（合并冲突待人工处理），先解决再重开", ErrWorktreeNeedsUser, e.WorktreeID)
			}
		}
	}
	branchMode, branch := normalizeTaskWorktreeBranch(in.BranchMode, in.Branch)
	if strings.TrimSpace(in.Branch) != "" {
		// 显式给了 Branch：mode 尊重调用方，branch 以调用方为准。
		branchMode = strings.TrimSpace(in.BranchMode)
		if branchMode == "" {
			branchMode = "new"
		}
		branch = strings.TrimSpace(in.Branch)
		if branchMode != "existing" {
			branchMode = "new"
		}
	}
	// 认领：existing 分支已被别的 linked worktree 检出时复用那棵树（与主路径同语义）。
	if branchMode == "existing" && branch != "" {
		if path, ok := s.worktreePathForBranch(ctx, task.RootID, branch); ok {
			return s.registerNodeWorktree(ctx, store, WorktreeEntry{
				TaskID: task.ID, WorktreeID: strings.TrimSpace(in.WorktreeID), Branch: branch,
				Path: path, RootID: task.RootID, RunflowNodeID: runflowNodeID, State: WorktreeStateActive,
			})
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = renderWorktreeName("", task)
		if runflowNodeID != "" {
			name = name + "-" + shortID(runflowNodeID)
		}
	}
	base := strings.TrimSpace(in.IntegrationBranch)
	var wt WorktreeInfo
	if base != "" && branchMode == "new" {
		if from, ok := s.Runner.(WorktreeBaseRunner); ok {
			wt, err = from.CreateTaskWorktreeFrom(ctx, task.RootID, name, branchMode, branch, base)
		} else {
			// 适配器没实现基线建树：退回 HEAD。宁可基线偏旧，也不要静默不建树。
			wt, err = s.Runner.CreateTaskWorktree(ctx, task.RootID, name, branchMode, branch)
		}
	} else {
		wt, err = s.Runner.CreateTaskWorktree(ctx, task.RootID, name, branchMode, branch)
	}
	if err != nil {
		return WorktreeEntry{}, err
	}
	if !worktreeDirUsable(wt.Path) {
		return WorktreeEntry{}, fmt.Errorf("worktree 创建没有产出可用目录（路径=%q），请重试", strings.TrimSpace(wt.Path))
	}
	// 分支名：new 时约等于目录名（CreateTaskWorktree 的 branch=new 用 name 当分支），
	// existing 时是调用方给的。registry 的 branch 落库以实际值为准。
	if branchMode == "new" {
		branch = name
	}
	return s.registerNodeWorktree(ctx, store, WorktreeEntry{
		TaskID: task.ID, WorktreeID: strings.TrimSpace(in.WorktreeID), Branch: branch,
		Path: wt.Path, RootID: wt.RootID, RunflowNodeID: runflowNodeID, State: WorktreeStateActive,
	})
}

// CloseNodeWorktreeInput 是一次「节点完成/取消 → 关闭归属 worktree」的请求。
type CloseNodeWorktreeInput struct {
	RootID        string
	TaskID        string
	RunflowNodeID string
	WorktreeID    string
	// RemoveDir 为 true 时连目录一起拆（仅在已合并/从未有活时由调用方置 true；
	// 冲突态禁止拆，见 service_worktree_merge.go 的守卫）。
	RemoveDir bool
	// DeleteBranch 为 true 时连分支一起删（只用 branch -d，见 gitview.DeleteBranch）。
	DeleteBranch bool
	// BranchProofDir 是删分支时用来证明「已合并」的目录 —— 合并实际发生的那个
	// checkout（嵌套时是任务树，不是主 checkout）。空则退回主 checkout。
	//
	// 为什么需要它：节点没有任何提交时合并不产生合并提交，此时 `branch -d` 的
	// 判据只能是「相对合并目标的 HEAD 是祖先」。拿主 checkout 当证明目录会在
	// 「任务树已有新提交、但还没并回主分支」的时间窗里误拒，分支永远留在仓库里
	// （隔离实例 7434 实测留下了 task-1-9a8fd007）。
	BranchProofDir string
}

// CloseNodeWorktree 按 RunflowNode 归属（或 worktree_id）把 registry 行翻到 closed，
// 可选拆目录/删分支。幂等：已 closed 直接返回。
// 守卫：state=needs_user 时拒绝关闭（冲突没解就拆 = 丢活）；目录还有别的
// active 引用时只翻状态不拆目录（引用计数判据，见 task_store_worktree_refs.go）。
func (s *Service) CloseNodeWorktree(ctx context.Context, in CloseNodeWorktreeInput) (WorktreeEntry, error) {
	store, task, err := s.loadForMove(ctx, strings.TrimSpace(in.RootID), strings.TrimSpace(in.TaskID))
	if err != nil {
		return WorktreeEntry{}, err
	}
	var entry WorktreeEntry
	if wid := strings.TrimSpace(in.WorktreeID); wid != "" {
		entry, err = store.GetWorktreeEntry(ctx, task.ID, wid)
	} else if nrid := strings.TrimSpace(in.RunflowNodeID); nrid != "" {
		entry, err = store.FindWorktreeEntryByRunflowNode(ctx, task.ID, nrid)
	} else {
		return WorktreeEntry{}, errors.New("node_run_id or worktree_id required")
	}
	if err != nil {
		return WorktreeEntry{}, err
	}
	if entry.State == WorktreeStateNeedsUser {
		return WorktreeEntry{}, fmt.Errorf("worktree %s 处于 needs_user（合并冲突未解），关闭会丢活 —— 先人工解决冲突", entry.WorktreeID)
	}
	if entry.State == WorktreeStateClosed {
		return entry, nil
	}
	if in.RemoveDir {
		if removed, err := s.removeNodeWorktreeDir(ctx, task, entry, in.DeleteBranch, in.BranchProofDir); err != nil {
			return entry, err
		} else {
			_ = removed
		}
	}
	return store.UpdateWorktreeEntryState(ctx, task.ID, entry.WorktreeID, WorktreeStateClosed, entry.MergedCommit, nil, "")
}

// removeNodeWorktreeDir 拆一棵 registry worktree 的目录（+ 可选删分支）。
// 不用 --force、不 stash、不覆盖：有用户改动时拒绝（ClassifyWorktreeRemoveBlockers）。
func (s *Service) removeNodeWorktreeDir(ctx context.Context, task Task, entry WorktreeEntry, deleteBranch bool, branchProofDir string) (bool, error) {
	// 引用计数：还有别的 active 引用钉着同一目录时只解绑（状态翻转），不拆目录。
	refs, err := store_worktreePathRefs(ctx, s, task, entry)
	if err != nil {
		return false, err
	}
	if refs > 0 {
		return false, nil
	}
	mainDir, err := s.taskWorktreeMainDir(ctx, task.RootID)
	if err != nil {
		return false, err
	}
	if err := s.assertWorktreeMatches(ctx, mainDir, entry.Path, entry.Branch); err != nil {
		return false, err
	}
	if isWT, wtErr := gitview.IsWorktree(entry.Path); wtErr == nil && isWT {
		blockers, bErr := gitview.ClassifyWorktreeRemoveBlockers(ctx, entry.Path)
		if bErr != nil {
			return false, fmt.Errorf("拆除 worktree 前读不了 %s 的 git 状态，不敢替你清理：%w", entry.Path, bErr)
		}
		if len(blockers.UserChanges) > 0 {
			return false, fmt.Errorf("worktree %s 里还有未提交的用户改动，不拆（先提交或暂存）：%v", entry.WorktreeID, blockers.UserChanges)
		}
		if len(blockers.AgentLeftovers) > 0 {
			gitview.CleanupAgentLeftovers(entry.Path, blockers.AgentLeftovers)
		}
		if err := gitview.RemoveWorktree(ctx, entry.Path); err != nil {
			return false, fmt.Errorf("拆除 worktree 失败：%w", err)
		}
	}
	if _, err := gitview.RemoveWorktreeDir(entry.Path); err != nil {
		// 目录没删干净不判失败（合并/拆登记已成），原因由调用方决定是否上报。
		return false, nil
	}
	if deleteBranch && strings.TrimSpace(entry.Branch) != "" {
		proofDir := strings.TrimSpace(branchProofDir)
		if proofDir == "" {
			proofDir = mainDir
		}
		if strings.TrimSpace(entry.MergedCommit) == "" {
			// 没有合并提交 = 分支相对合并目标没有带来任何提交（git 判「已经是最新」）。
			// 这时只能拿合并目标的 HEAD 当判据：主 checkout 上 -d 会在「任务树还没
			// 并回主分支」的时间窗里误拒，分支就永久残留。
			_ = gitview.DeleteBranch(ctx, proofDir, entry.Branch)
		} else {
			// 已并入合并提交才删（嵌套时并入的是任务树分支，主 checkout 上的 -d 会误拒）。
			_ = gitview.DeleteBranchMergedAt(ctx, proofDir, entry.Branch, entry.MergedCommit)
		}
	}
	return true, nil
}

func store_worktreePathRefs(ctx context.Context, s *Service, task Task, entry WorktreeEntry) (int, error) {
	store, err := s.taskStore(task.RootID)
	if err != nil {
		return 0, err
	}
	return store.WorktreePathReferenceCount(ctx, entry.Path, task.ID, entry.WorktreeID)
}

// shortID 取完整 id 的稳定短哈希。绝不能截前 8 个字符：RunflowNode id 形如
// run-<hex>:<node>:<loop>:<iteration>:<attempt>，同一次 Run 的所有节点前 8 位
// 完全相同，截断会让不同节点/不同 loop 轮次撞进同一棵 worktree 和分支。
func shortID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:8]
}
