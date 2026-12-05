package kanban

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mindfs/server/internal/gitview"
)

// ensureTaskWorktreeReady 保证「勾了 worktree 的任务」此刻已经有一棵可用的树。
//
// 与 ensureTaskWorktree 的差别只在调用语义：建卡时就该把树建出来（用户勾选
// 之后立刻能看到目录与分支），而不是等到某个节点要跑才发现没有树。路径已填时
// 完全不动 —— 判断交给 ensureTaskWorktree（目录失效会先尝试自动重建）。
func (s *Service) ensureTaskWorktreeReady(ctx context.Context, store *TaskStore, task Task) (Task, error) {
	if !task.CreateWorktree {
		return task, nil
	}
	return s.ensureTaskWorktree(ctx, store, task)
}

func (s *Service) ensureTaskWorktree(ctx context.Context, store *TaskStore, task Task) (Task, error) {
	if !task.CreateWorktree {
		return task, nil
	}
	// 失效时自动重建，但**不替用户丢代码**：目录没了以后分支可能还在（代码在
	// 分支上）也可能已经跟着删了。自动路径先认领仍存在的分支；分支确实没了才按
	// 原本的建树语义新开一条（此时没有内容可丢）。显式 RebuildTaskWorktree 保留，
	// 用于用户主动重试与看错误。
	if p := strings.TrimSpace(task.WorktreePath); p != "" {
		if worktreeDirUsable(p) {
			return task, nil
		}
		rebuilt, err := s.rebuildDeletedTaskWorktree(ctx, store, task)
		if err != nil {
			return task, fmt.Errorf("worktree 目录已不存在（%s），自动重建失败：%w", p, err)
		}
		return rebuilt, nil
	}
	if s.Runner == nil {
		return task, errors.New("task runner not configured")
	}
	branchMode, branch := normalizeTaskWorktreeBranch(task.WorktreeBranchMode, task.WorktreeBranch)
	// 共享 worktree（用户 2026-10-26 要求）：选了「已有分支」而这个分支已经被
	// 某个 linked worktree 检出时，直接认领那个目录，不再新建。
	//
	// 不认领的话 git 必然报 "branch is already checked out"，而后端只能把这个错
	// 原样抛给用户 —— 但那其实是个合法请求：「让这个任务去那棵树里干活」。
	// 认领结果与新建走同一个写入出口（SetWorktreeRefsAndTask），下游（agent 的 cwd、
	// 收尾、界面徽标）拿到的是同一种「任务钉在某个 worktree 上」的状态。
	if branchMode == "existing" && branch != "" {
		if path, ok := s.worktreePathForBranch(ctx, task.RootID, branch); ok {
			task.WorktreeRootID = task.RootID
			task.WorktreePath = path
			task.WorktreeBuilt = true
			task.AuxFlags.SessionError = ""
			task.UpdatedAt = time.Now().UTC()
			if err := store.SetWorktreeRefsAndTask(ctx, task); err != nil {
				return task, err
			}
			// WP-04 多 worktree：主 worktree 双写 registry（node_run_id 空）。
			// best-effort：失败不回滚 legacy（见 registerPrimaryWorktree）。
			s.registerPrimaryWorktree(ctx, store, task)
			return task, nil
		}
	}
	name := renderWorktreeName("", task)
	wt, err := s.Runner.CreateTaskWorktree(ctx, task.RootID, name, branchMode, branch)
	if err != nil {
		return task, err
	}
	return s.commitCreatedTaskWorktree(ctx, store, task, wt)
}

// worktreePruner 是 Runner 的可选能力：git 里可能还留着指向已删目录的
// worktree 登记，不先清掉的话 add 会报 "missing but already registered"。
type worktreePruner interface {
	PruneTaskWorktrees(ctx context.Context, rootID string) error
}

// rebuildDeletedTaskWorktree 是 prepare 阶段的自动重建路径。
//
// 与显式 RebuildTaskWorktree 的区别：先尝试**认领仍存在的分支**，而不是直接
// `-b` 撞 "branch already exists"。分支真的没了才回到原本的建树语义 —— 这时
// 没有代码可丢，新建和用户点重建是同一结果。
func (s *Service) rebuildDeletedTaskWorktree(ctx context.Context, store *TaskStore, task Task) (Task, error) {
	if s.Runner == nil {
		return task, errors.New("task runner not configured")
	}
	if pruner, ok := s.Runner.(worktreePruner); ok {
		if err := pruner.PruneTaskWorktrees(ctx, task.RootID); err != nil {
			return task, err
		}
	}
	// 陈旧归属先清：重建失败时任务不能继续指着一个已删除的目录。
	task.WorktreePath = ""
	task.WorktreeRootID = ""
	if err := store.ClearWorktreeRefs(ctx, task.ID); err != nil {
		return task, err
	}
	branchMode, branch := normalizeTaskWorktreeBranch(task.WorktreeBranchMode, task.WorktreeBranch)
	name := renderWorktreeName("", task)
	attach := branch
	if branchMode != "existing" || attach == "" {
		attach = name
	}
	if wt, err := s.Runner.CreateTaskWorktree(ctx, task.RootID, name, "existing", attach); err == nil &&
		worktreeDirUsable(wt.Path) {
		return s.commitCreatedTaskWorktree(ctx, store, task, wt)
	}
	return s.ensureTaskWorktree(ctx, store, task)
}

func (s *Service) commitCreatedTaskWorktree(ctx context.Context, store *TaskStore, task Task, wt WorktreeInfo) (Task, error) {
	// 拿到一个不可用的路径就当没建过：**不写库、不写 worktree_built**。
	//
	// 为什么必须在这里拦：空路径会让下游两处同时说谎 —— agent 拿到空的
	// RuntimeRootPath（service.go 取的就是 task.WorktreePath），于是**在主 checkout
	// 里跑**，改的是主干；界面那边看到「建过 + 路径为空」，把没建过树的活说成
	// 「已收尾」。两个后果都不可逆，所以宁可当失败、让用户重建。
	if !worktreeDirUsable(wt.Path) {
		return task, fmt.Errorf("worktree 创建没有产出可用目录（路径=%q），请点「重建 worktree」重试", strings.TrimSpace(wt.Path))
	}
	now := time.Now().UTC()
	task.WorktreeRootID = wt.RootID
	task.WorktreePath = wt.Path
	// 记住「建过」：之后清归属（收尾拆目录）会清掉路径，但不该把这条事实一起抹掉，
	// 否则界面分不出「从没建过」和「建过、记录丢了」。
	task.WorktreeBuilt = true
	task.AuxFlags.SessionError = ""
	task.UpdatedAt = now
	// 归属只有一个写入出口（SetWorktreeRefsAndTask），且与状态更新同一事务 ——
	// 理由见 task_store.go 的 updateTaskCore。
	if err := store.SetWorktreeRefsAndTask(ctx, task); err != nil {
		return task, err
	}
	// WP-04 多 worktree：主 worktree 双写 registry（node_run_id 空）。best-effort。
	s.registerPrimaryWorktree(ctx, store, task)
	return task, nil
}

// ClearTaskWorktree 清掉任务记录的 worktree 归属（路径 + root id）。
//
// **只给收尾流程用**（它拆掉目录之后清归属）。搬会话不要调它 —— repoint 曾经调过，
// 一次纯搬会话把还在用的任务目录记录清成空，卡片随即显示「已收尾」。见
// usecase/session_repoint.go 里那段刻意不调的注释。
//
// 保留 worktree_built：拆掉目录不等于没建过，界面要靠它显示「已收尾」而不是
// 退回「没建过」。
func (s *Service) ClearTaskWorktree(ctx context.Context, rootID, taskID string) error {
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(task.WorktreePath) == "" && strings.TrimSpace(task.WorktreeRootID) == "" {
		return nil
	}
	// 只清归属两列，不整行写回 —— 理由见 TaskStore.ClearWorktreeRefs。
	if err := store.ClearWorktreeRefs(ctx, task.ID); err != nil {
		return err
	}
	if detail, err := store.GetDetail(ctx, task.ID); err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(task.RootID, detail)
	}
	return nil
}

// RebuildTaskWorktree 重建已删除的任务 worktree（显式入口）。
//
// prepare 阶段已经会自动重建（见 rebuildDeletedTaskWorktree）；这里保留显式
// 入口，用于用户主动重试，并把失败原因写回任务卡片。自动路径先认领仍存在的
// 分支，所以「分支还在」不再是必须让用户裁决的错误。
//
// 幂等：目录还在时直接返回当前详情，不重复建树。
func (s *Service) RebuildTaskWorktree(ctx context.Context, in MoveInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if !task.CreateWorktree {
		return TaskDetail{}, errors.New("task has no worktree")
	}
	if worktreeDirUsable(task.WorktreePath) {
		return store.GetDetail(ctx, task.ID)
	}
	// 清掉陈旧路径，让 ensureTaskWorktree 走建树分支而不是撞上「目录已不存在」那条例外。
	// 落库也要清：重建失败时任务不能继续指着一个已删除的目录（卡片会显示「已收尾」）。
	task.WorktreePath = ""
	task.WorktreeRootID = ""
	if err := store.ClearWorktreeRefs(ctx, task.ID); err != nil {
		return TaskDetail{}, err
	}
	updated, err := s.rebuildDeletedTaskWorktree(ctx, store, task)
	if err != nil {
		// 失败原因记到任务上：卡片本来就会渲染 session_error，用户不必去翻日志
		// （典型是 branch already exists，需要他决定怎么处理那个分支）。
		_ = s.recordTaskError(ctx, store, task, err.Error())
		return store.GetDetail(ctx, task.ID)
	}
	detail, err := store.GetDetail(ctx, updated.ID)
	if err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(updated.RootID, detail)
	}
	return detail, err
}

// worktreePathForBranch 找出「已经检出这个分支的 linked worktree」目录。
//
// 共享 worktree 的认领判据就是它：用户在新建面板选「已有分支」，那个分支可能
// 正被别的任务（或用户自己 wt-add 出来的）worktree 占着，直接复用那棵树即可。
//
// **主 checkout 一律不认**（`item.Current`）：把它当任务 worktree 会让 agent 直接在
// 主干上改，与「隔离在 worktree 里干活」这件事正好相反。
//
// 读不到列表（不是仓库 / git 报错）返回 false，让调用方落回原本的建树路径 ——
// 由 git 自己去报 "branch is already checked out"，这里不吞错、也不编一条
// 自己猜的错。
func (s *Service) worktreePathForBranch(ctx context.Context, rootID, branch string) (string, bool) {
	// ListWorktrees 报的是去前缀的短名（refs/heads/ 已被剥掉），这里对齐一下，
	// 否则用户从别处粘来的全名永远匹配不上。
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if branch == "" {
		return "", false
	}
	mainDir, err := s.taskWorktreeMainDir(ctx, rootID)
	if err != nil {
		return "", false
	}
	list, err := gitview.ListWorktrees(ctx, mainDir)
	if err != nil {
		return "", false
	}
	for _, item := range list.Items {
		if item.Current || item.Branch != branch {
			continue
		}
		path := strings.TrimSpace(item.Path)
		if path == "" || !worktreeDirUsable(path) {
			continue
		}
		return path, true
	}
	return "", false
}

func renderWorktreeName(tpl string, task Task) string {
	name := strings.TrimSpace(tpl)
	if name == "" {
		name = "task-{task_number}"
	}
	replacements := map[string]string{
		"task_id":       task.ID,
		"task_number":   strconv.Itoa(task.TaskNumber),
		"root_id":       task.RootID,
		"template_name": task.TaskTemplateName,
		"task_name":     task.Name,
	}
	for key, value := range replacements {
		name = strings.ReplaceAll(name, "{"+key+"}", value)
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "task-0" {
		name = filepath.Base(task.ID)
	}
	return name
}

func normalizeTaskWorktreeBranch(mode, branch string) (string, string) {
	mode = strings.TrimSpace(mode)
	branch = strings.TrimSpace(branch)
	if mode != "existing" {
		return "new", ""
	}
	if branch == "" {
		return "new", ""
	}
	return "existing", branch
}
