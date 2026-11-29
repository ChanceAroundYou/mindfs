package usecase

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/gitview"
	"mindfs/server/internal/session"
)

// 会话标题栏「工作区 / worktree」面板的服务端编排。
//
// 这个文件把四类生命周期动作（新建 / 切换 / 关闭 / 合并）收敛到一套接口里，全部复用
// gitview 的既有原语与 session.Manager 的 repoint / 归属写入，不直接 exec git。
// 会话侧的状态（work_dir / related_worktree）由 RepointSession 负责搬移与广播；
// 这里只负责「选哪个目录、能不能动、动完怎么收尾」。
//
// 安全边界（用户明确要求「会话私有工作区」）：
//   - 关闭 / 合并只能作用于「本会话拥有」或「无人占用」的 worktree；被别的会话或
//     看板任务占用的，一律拒绝，避免误删别人的活。
//   - 源路径必须来自本仓库 ListWorktrees 的集合，绝不把面板传来的任意目录拿去删。
//   - 有未提交改动 / 未合并提交时默认拒绝；force 才丢弃，且丢弃未合并提交时保留分支。

// SessionWorktreeOwner 是某个 worktree 的一个使用者（会话）。
type SessionWorktreeOwner struct {
	SessionKey string `json:"session_key"`
	Name       string `json:"name"`
	Running    bool   `json:"running"`
}

// SessionWorktreeItem 是工作区列表里的一项。
type SessionWorktreeItem struct {
	Path        string                 `json:"path"`
	Branch      string                 `json:"branch,omitempty"`
	Head        string                 `json:"head,omitempty"`
	IsMain      bool                   `json:"is_main"`
	CurrentCwd  bool                   `json:"current_cwd"`
	Owners      []SessionWorktreeOwner `json:"owners"`
	OwnedByTask bool                   `json:"owned_by_task"`
	Dirty       bool                   `json:"dirty"`
	Merged      bool                   `json:"merged"`
	Mergeable   bool                   `json:"mergeable"`
	// LastActiveAt 用目录 mtime 表示最后一次活动，前端据此排序（主分支固定第一，
	// 当前分支第二，其余按此倒序）。缺失时为空，前端排到最后。
	LastActiveAt string `json:"last_active_at,omitempty"`
	// BlockedReason 非空时前端据此禁用「合并 / 关闭」并给出解释。
	BlockedReason string `json:"blocked_reason,omitempty"`
}

// SessionWorktreeState 是 GET / 动作后统一返回的面板快照。
type SessionWorktreeState struct {
	RootID          string                `json:"root_id"`
	SessionKey      string                `json:"session_key"`
	WorkDir         string                `json:"work_dir"`
	RuntimeRootPath string                `json:"runtime_root_path"`
	CwdIsWorktree   bool                  `json:"cwd_is_worktree"`
	CwdBranch       string                `json:"cwd_branch,omitempty"`
	MainCheckout    string                `json:"main_checkout,omitempty"`
	RepoOK          bool                  `json:"repo_ok"`
	CanRepoint      bool                  `json:"can_repoint"`
	Running         bool                  `json:"running"`
	BindingAgent    string                `json:"binding_agent,omitempty"`
	Worktrees       []SessionWorktreeItem `json:"worktrees"`
}

// SessionWorktreeActionInput 是 POST 的统一入参。Action 区分四类动作。
type SessionWorktreeActionInput struct {
	RootID       string
	Key          string
	Action       string // create | repoint | close | merge | delete
	BranchMode   string // create: new | existing
	Branch       string // create: 分支名
	TargetPath   string // repoint / close / delete: 目标 worktree 或目录
	SourcePath   string // merge: 源 worktree
	TargetBranch string // merge: 合入的分支，空 = 主 checkout 当前分支
	FastForward  bool
	Force        bool // close / delete: 丢弃未提交改动 / 未合并提交
	// DeleteBranch：close 合并成功后删掉已合并的分支；merge 隐含 remove_after。
	DeleteBranch bool
	// RemoveAfter：merge 成功后顺手关掉源 worktree。DeleteBranch 会隐含它。
	RemoveAfter bool
	// Confirm：物理删除的二次确认词，等于分支名；detached 时为目录名。
	// 服务端逐字校验，不能只靠前端弹窗。
	Confirm string
}

// sessionWorktreeCreator 是可选的 Registry 能力：建一个会话私有 worktree（Register:false），
// 返回它的绝对路径。由 AppContext 实现（复用既有的 .worktree 命名 + .git/info/exclude）。
// 用可选接口而不是把建树逻辑塞进 usecase，是为了不把「会话私有命名」这套 api 侧约定
// 搬进来再写第二份。
type sessionWorktreeCreator interface {
	CreateSessionWorktreePath(ctx context.Context, rootID, branchMode, branch string) (string, error)
}

type sessionMetaBroadcaster interface {
	BroadcastSessionMetaUpdated(rootID string, sess *session.Session)
}

// WorktreeActionError 是带结构化信息的动作失败：合并预检冲突要带文件清单，前端要渲染。
type WorktreeActionError struct {
	Code    string   `json:"error"`
	Message string   `json:"message"`
	Files   []string `json:"files,omitempty"`
}

func (e *WorktreeActionError) Error() string { return e.Message }

func worktreeConflictError(reason string, files []string) *WorktreeActionError {
	msg := strings.TrimSpace(reason)
	if msg == "" {
		msg = "合并会冲突"
	}
	return &WorktreeActionError{Code: "merge_conflict", Message: msg, Files: files}
}

// SessionWorktreeState 读取面板所需的完整快照。
func (s *Service) SessionWorktreeState(ctx context.Context, rootID, key string) (SessionWorktreeState, error) {
	if err := s.ensureRegistry(); err != nil {
		return SessionWorktreeState{}, err
	}
	root, err := s.Registry.GetRoot(strings.TrimSpace(rootID))
	if err != nil {
		return SessionWorktreeState{}, err
	}
	manager, err := s.Registry.GetSessionManager(strings.TrimSpace(rootID))
	if err != nil {
		return SessionWorktreeState{}, err
	}
	key = strings.TrimSpace(key)
	sess, err := manager.Get(ctx, key, 0)
	if err != nil || sess == nil {
		return SessionWorktreeState{}, fmt.Errorf("会话不存在：%s", key)
	}
	return s.buildWorktreeState(ctx, root, sess)
}

// ApplySessionWorktreeAction 执行一次动作，返回动作后的最新快照。
func (s *Service) ApplySessionWorktreeAction(ctx context.Context, in SessionWorktreeActionInput) (SessionWorktreeState, RepointSessionOutput, error) {
	if err := s.ensureRegistry(); err != nil {
		return SessionWorktreeState{}, RepointSessionOutput{}, err
	}
	rootID := strings.TrimSpace(in.RootID)
	root, err := s.Registry.GetRoot(rootID)
	if err != nil {
		return SessionWorktreeState{}, RepointSessionOutput{}, err
	}
	manager, err := s.Registry.GetSessionManager(rootID)
	if err != nil {
		return SessionWorktreeState{}, RepointSessionOutput{}, err
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		return SessionWorktreeState{}, RepointSessionOutput{}, errors.New("session key required")
	}
	sess, err := manager.Get(ctx, key, 0)
	if err != nil || sess == nil {
		return SessionWorktreeState{}, RepointSessionOutput{}, fmt.Errorf("会话不存在：%s", key)
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	var repointed RepointSessionOutput
	switch action {
	case "create":
		repointed, err = s.createSessionWorktree(ctx, root, sess, in)
	case "repoint":
		repointed, err = s.RepointSession(ctx, RepointSessionInput{
			RootID: rootID, Key: key, TargetPath: strings.TrimSpace(in.TargetPath),
		})
	case "close":
		err = s.closeSessionWorktree(ctx, root, sess, in)
	case "delete":
		err = s.deleteSessionWorktree(ctx, root, sess, in)
	case "merge":
		err = s.mergeSessionWorktree(ctx, root, sess, in)
	default:
		err = fmt.Errorf("未知动作：%s", in.Action)
	}
	if err != nil {
		return SessionWorktreeState{}, repointed, err
	}

	// 动作可能改了会话的 WorkDir / RelatedWorktree（repoint / close / create），重读一次再出快照。
	updated, gerr := manager.Get(ctx, key, 0)
	if gerr == nil && updated != nil {
		sess = updated
	}
	state, serr := s.buildWorktreeState(ctx, root, sess)
	if serr != nil {
		return SessionWorktreeState{}, repointed, serr
	}
	return state, repointed, nil
}

// createSessionWorktree 建一个会话私有 worktree，然后把会话搬进去。
func (s *Service) createSessionWorktree(ctx context.Context, root fs.RootInfo, sess *session.Session, in SessionWorktreeActionInput) (RepointSessionOutput, error) {
	creator, ok := s.Registry.(sessionWorktreeCreator)
	if !ok {
		return RepointSessionOutput{}, errors.New("当前节点不支持创建会话工作区")
	}
	branchMode := strings.TrimSpace(in.BranchMode)
	if branchMode == "" {
		branchMode = "new"
	}
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		return RepointSessionOutput{}, errors.New("分支名不能为空")
	}
	path, err := creator.CreateSessionWorktreePath(ctx, root.ID, branchMode, branch)
	if err != nil {
		return RepointSessionOutput{}, err
	}
	return s.RepointSession(ctx, RepointSessionInput{RootID: root.ID, Key: sess.Key, TargetPath: path})
}

// closeSessionWorktree 关掉一个 worktree：先安全移除目录，再把会话搬回主 checkout。
// 分支保留，方便事后找回未合并提交。
func (s *Service) closeSessionWorktree(ctx context.Context, root fs.RootInfo, sess *session.Session, in SessionWorktreeActionInput) error {
	return s.removeSessionWorktree(ctx, root, sess, in, false)
}

// deleteSessionWorktree 物理删除：在 close 的全部动作之上，强制删掉分支（含未合并提交）。
// 只允许在明确输入确认词后执行；测试也只碰临时仓库。
func (s *Service) deleteSessionWorktree(ctx context.Context, root fs.RootInfo, sess *session.Session, in SessionWorktreeActionInput) error {
	return s.removeSessionWorktree(ctx, root, sess, in, true)
}

// removeSessionWorktree 是 close / delete 的共同实现。
//
// 顺序不能反：先搬 cwd 再拆目录，RemoveWorktree 因 lock / 权限等非 dirty 原因失败时，
// 会话已经指向主 checkout，而 worktree 目录还留在盘上，留下半截状态且重试无门。
func (s *Service) removeSessionWorktree(ctx context.Context, root fs.RootInfo, sess *session.Session, in SessionWorktreeActionInput, purge bool) error {
	target := filepath.Clean(strings.TrimSpace(in.TargetPath))
	item, err := s.findWorktree(ctx, root, target)
	if err != nil {
		// 上一次关闭已经拆掉目录、却卡在搬 cwd：目标正是会话当前 cwd 且目录确已不在时，
		// 只补做搬运，让「重试关闭」可以收敛，而不是报「不是本仓库的 worktree」。
		if sess != nil && sessionDirOf(sess) == target {
			if _, statErr := os.Stat(target); os.IsNotExist(statErr) {
				return s.repointOutOfWorktree(ctx, root.ID, sess)
			}
		}
		return err
	}
	if item.IsMain {
		if purge {
			return errors.New("不能物理删除项目主 checkout")
		}
		return errors.New("不能关闭项目主 checkout")
	}
	manifest, err := s.worktreeManifest(ctx, root, sess)
	if err != nil {
		return err
	}
	entry := manifest[target]
	if entry == nil {
		return fmt.Errorf("目标不是本仓库的 worktree：%s", target)
	}
	if entry.OwnedByTask {
		if purge {
			return errors.New("这个工作区由看板任务管理，不能从会话里物理删除")
		}
		return errors.New("这个工作区由看板任务管理，不能从会话里关闭")
	}
	for _, owner := range entry.Owners {
		if owner.SessionKey == sess.Key {
			continue
		}
		if owner.Running {
			return fmt.Errorf("工作区正在被会话「%s」使用，先结束它", owner.Name)
		}
		if purge {
			return fmt.Errorf("工作区还被会话「%s」占用，不能物理删除", owner.Name)
		}
		return fmt.Errorf("工作区还被会话「%s」占用，不能关闭", owner.Name)
	}

	// 物理删除的防线必须在任何文件操作之前：没带 force 或确认词不逐字匹配，
	// 目录、分支、元数据都不许动。确认词用分支名；detached 时退化为目录名。
	if purge {
		if !in.Force {
			return errors.New("物理删除必须显式带 force")
		}
		expected := strings.TrimSpace(entry.Branch)
		if expected == "" {
			expected = filepath.Base(target)
		}
		if strings.TrimSpace(in.Confirm) != expected {
			return fmt.Errorf("确认词不匹配：请输入 %q", expected)
		}
	}

	// 移除前先做无副作用的安全判定：dirty 拒绝必须发生在搬 cwd、迁移、清理之前，
	// 否则用户看到失败时工作区已经被动过。
	blockers, bErr := gitview.ClassifyWorktreeRemoveBlockers(ctx, target)
	if bErr != nil {
		return bErr
	}
	if len(blockers.UserChanges) > 0 && !in.Force {
		return fmt.Errorf("工作区还有未提交的改动（%s），确认丢弃再加 force", strings.Join(blockers.UserChanges, "、"))
	}

	// 会话自己就在这个目录里：删的正是它的 cwd，活进程必须先停下。
	// 这一步只做内存判断；被拒绝时还没动过任何文件。
	if sessionDirOf(sess) == target {
		if pool := s.Registry.GetAgentPool(); pool != nil &&
			pool.HasActiveUse(agentPoolSessionKey(sess.Key, session.InferAgentFromSession(sess))) {
			return errors.New("会话正在回复，等这一轮结束再关闭工作区")
		}
	}

	// 上传物必须在清理 .mindfs 之前迁回主 checkout；顺序反了会连同目录一起删掉。
	mainDir, _ := gitview.MainCheckoutPath(ctx, target)
	if strings.TrimSpace(mainDir) == "" {
		mainDir = root.RootPath
	}
	if _, err := gitview.MigrateWorktreeUploads(target, mainDir); err != nil {
		return err
	}

	if len(blockers.AgentLeftovers) > 0 {
		gitview.CleanupAgentLeftovers(target, blockers.AgentLeftovers)
	}

	if err := gitview.RemoveWorktree(ctx, target); err != nil {
		if !in.Force {
			return err
		}
		// force：绕过 git 对脏工作区的保护。
		if ferr := gitview.RemoveWorktreeForce(ctx, target); ferr != nil {
			return ferr
		}
	}
	if _, err := gitview.RemoveWorktreeDir(target); err != nil {
		return err
	}

	// 目录真的拆掉了，才把会话搬回主 checkout。拆除失败时 cwd 仍指向原 worktree，
	// 用户解锁 / 修权限后重试即可，不会出现「cwd 在主 checkout、目录还在」的半截状态。
	if sessionDirOf(sess) == target {
		if err := s.repointOutOfWorktree(ctx, root.ID, sess); err != nil {
			return err
		}
	}
	// cwd 不在目标目录、但 related_worktree 仍指向它时，也要摘掉归属；否则工作区
	// 已经拆了，下一次快照还会把这个会话当成它的占用者。
	if err := s.clearRelatedWorktreeIfTarget(ctx, root.ID, sess, target); err != nil {
		return err
	}

	// 物理删除要连分支一起清，哪怕提交还没合并进主线 —— 这正是它与「移除」的区别。
	// 先拆 worktree 再删分支：分支被工作区占用时 git 会拒绝删除。
	if purge && strings.TrimSpace(entry.Branch) != "" {
		if err := gitview.DeleteBranchForce(ctx, mainDir, entry.Branch); err != nil {
			return fmt.Errorf("目录已删除，但分支 %s 删除失败：%w", entry.Branch, err)
		}
		return nil
	}

	// 只有「已合并」且明确要删分支时才 -d；force 丢弃未合并提交时保留分支，可事后找回。
	if in.DeleteBranch && strings.TrimSpace(entry.Branch) != "" {
		targetBranch := s.mainBranchOf(ctx, mainDir)
		if merged, mErr := gitview.BranchMergedInto(ctx, mainDir, entry.Branch, targetBranch); mErr == nil && merged {
			if err := gitview.DeleteBranch(ctx, mainDir, entry.Branch); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeSessionWorktree 把源 worktree 的分支合进主 checkout 当前分支。
func (s *Service) mergeSessionWorktree(ctx context.Context, root fs.RootInfo, sess *session.Session, in SessionWorktreeActionInput) error {
	sourcePath := filepath.Clean(strings.TrimSpace(in.SourcePath))
	item, err := s.findWorktree(ctx, root, sourcePath)
	if err != nil {
		return err
	}
	if item.IsMain {
		return errors.New("不能把项目主 checkout 当合并源")
	}
	branch := strings.TrimSpace(item.Branch)
	if branch == "" {
		return errors.New("这个工作区处于 detached HEAD，没有可合并的分支")
	}
	// 合并和关闭一样只能动「本会话拥有」或「无人占用」的 worktree；别人的分支
	// 不能被另一个会话直接并进主线。
	manifest, err := s.worktreeManifest(ctx, root, sess)
	if err != nil {
		return err
	}
	entry := manifest[sourcePath]
	if entry == nil {
		return fmt.Errorf("目标不是本仓库的 worktree：%s", sourcePath)
	}
	if entry.OwnedByTask {
		return errors.New("这个工作区由看板任务管理，不能从会话里合并")
	}
	for _, owner := range entry.Owners {
		if sess != nil && owner.SessionKey == sess.Key {
			continue
		}
		if owner.Running {
			return fmt.Errorf("工作区正在被会话「%s」使用，先结束它", owner.Name)
		}
		return fmt.Errorf("工作区还被会话「%s」占用，不能合并", owner.Name)
	}
	mainDir, err := gitview.MainCheckoutPath(ctx, sourcePath)
	if err != nil || strings.TrimSpace(mainDir) == "" {
		mainDir = root.RootPath
	}
	target := strings.TrimSpace(in.TargetBranch)
	if target == "" {
		target = s.mainBranchOf(ctx, mainDir)
	}
	// 先干跑判定：不 clean 就带着冲突文件返错，主 checkout 一个字节都不动。
	feasible, err := gitview.CanMergeCleanly(ctx, mainDir, branch, target)
	if err != nil {
		return err
	}
	if !feasible.Clean {
		return worktreeConflictError(feasible.Reason, feasible.Files)
	}
	if _, err := gitview.MergeBranch(ctx, gitview.MergeOptions{
		Source:       branch,
		Target:       target,
		FastForward:  in.FastForward,
		MainDir:      mainDir,
		WorktreePath: sourcePath,
	}); err != nil {
		return err
	}
	// merge 成功后才考虑收尾：删分支隐含先移除 worktree（分支被检出的目录不能删）。
	if in.RemoveAfter || in.DeleteBranch {
		closeIn := SessionWorktreeActionInput{
			RootID:       root.ID,
			Key:          sessKeyOrEmpty(sess),
			TargetPath:   sourcePath,
			Force:        in.Force,
			DeleteBranch: in.DeleteBranch,
		}
		if err := s.closeSessionWorktree(ctx, root, sess, closeIn); err != nil {
			return err
		}
	}
	return nil
}

func sessKeyOrEmpty(sess *session.Session) string {
	if sess == nil {
		return ""
	}
	return sess.Key
}

// repointOutOfWorktree 把会话搬回项目主 checkout（不搬转录时就地清 cwd / 归属）。
func (s *Service) repointOutOfWorktree(ctx context.Context, rootID string, sess *session.Session) error {
	manager, err := s.Registry.GetSessionManager(rootID)
	if err != nil {
		return err
	}
	agentName := session.InferAgentFromSession(sess)
	bound := false
	if binding, err := manager.FindAgentBinding(ctx, sess.Key, agentName); err == nil && binding != nil && strings.TrimSpace(binding.AgentSessionID) != "" {
		bound = true
	}
	if bound {
		_, err := s.RepointSession(ctx, RepointSessionInput{RootID: rootID, Key: sess.Key, TargetPath: ""})
		return err
	}
	// 没绑定 agent：没有转录要搬，直接清 cwd 与归属，并广播一次让前端实时回落。
	if _, err := manager.SetWorkDir(ctx, sess.Key, ""); err != nil {
		return err
	}
	if _, err := manager.ClearRelatedWorktree(ctx, sess.Key); err != nil {
		return err
	}
	if updated, err := manager.Get(ctx, sess.Key, 0); err == nil && updated != nil {
		if b, ok := s.Registry.(sessionMetaBroadcaster); ok {
			b.BroadcastSessionMetaUpdated(rootID, updated)
		}
	}
	return nil
}

// clearRelatedWorktreeIfTarget 只清仍指向已拆目录的归属，不碰别的绑定。
func (s *Service) clearRelatedWorktreeIfTarget(ctx context.Context, rootID string, sess *session.Session, target string) error {
	manager, err := s.Registry.GetSessionManager(rootID)
	if err != nil {
		return err
	}
	current, err := manager.Get(ctx, sess.Key, 0)
	if err != nil || current == nil || current.RelatedWorktree == nil {
		return nil
	}
	if filepath.Clean(strings.TrimSpace(current.RelatedWorktree.Path)) != target {
		return nil
	}
	if _, err := manager.ClearRelatedWorktree(ctx, sess.Key); err != nil {
		return err
	}
	if updated, err := manager.Get(ctx, sess.Key, 0); err == nil && updated != nil {
		if b, ok := s.Registry.(sessionMetaBroadcaster); ok {
			b.BroadcastSessionMetaUpdated(rootID, updated)
		}
	}
	return nil
}

// buildWorktreeState 组装快照。逐 worktree 的 dirty / merged / mergeable 有界计算：
// worktree 数量很小，逐个算可接受；任一项算不出来只降级该项，不牵连整批。
func (s *Service) buildWorktreeState(ctx context.Context, root fs.RootInfo, sess *session.Session) (SessionWorktreeState, error) {
	manager, err := s.Registry.GetSessionManager(root.ID)
	if err != nil {
		return SessionWorktreeState{}, err
	}
	pool := s.Registry.GetAgentPool()
	runtimeRoot := session.RuntimeRootPath(sess)

	state := SessionWorktreeState{
		RootID:          root.ID,
		SessionKey:      sess.Key,
		WorkDir:         sess.WorkDir,
		RuntimeRootPath: runtimeRoot,
		Worktrees:       []SessionWorktreeItem{},
	}
	agentName := session.InferAgentFromSession(sess)
	state.BindingAgent = agentName
	if binding, err := manager.FindAgentBinding(ctx, sess.Key, agentName); err == nil && binding != nil && strings.TrimSpace(binding.AgentSessionID) != "" {
		state.CanRepoint = true
	}
	state.Running = pool != nil && pool.HasActiveUse(agentPoolSessionKey(sess.Key, agentName))
	if state.Running {
		state.CanRepoint = false
	}

	// RepoOK 必须用 HasRepo 判，不能靠 ListWorktrees 是否报错：后者对「非 git 仓库」
	// 刻意返回空列表 + nil error（与 ListStatus 一致），否则前端会把一句
	// "not a git repository" 当面板错误渲染。
	if hasRepo, hErr := gitview.HasRepo(ctx, root.RootPath); hErr == nil && hasRepo {
		state.RepoOK = true
	}
	list, err := gitview.ListWorktrees(ctx, root.RootPath)
	if err != nil {
		// 非 git 仓库不是错误：面板降级为「只能切换任意目录」。
		state.RepoOK = false
		return state, nil
	}
	mainDir, _ := gitview.MainCheckoutPath(ctx, root.RootPath)
	if strings.TrimSpace(mainDir) == "" {
		mainDir = root.RootPath
	}
	state.MainCheckout = mainDir
	targetBranch := s.mainBranchOf(ctx, mainDir)

	// 占用者枚举失败时必须失败关闭：把「查不到」当成「没人占用」会让 close/merge
	// 直接动别人的工作区。
	metas, err := manager.ListMetas(ctx)
	if err != nil {
		return SessionWorktreeState{}, err
	}
	ownersByPath := worktreeOwners(metas, pool)

	// runtime_root_path 为空表示会话在主 checkout：空串不是「没有目录」，而是
	// 「回主 checkout」的约定。列表里主项必须据此标成当前行，前端才能高亮它、
	// 并收起指向自己的「切换」。CwdIsWorktree 仍只看 worktree 项。
	currentPath := filepath.Clean(runtimeRoot)
	if strings.TrimSpace(runtimeRoot) == "" {
		currentPath = filepath.Clean(mainDir)
	}

	for _, wt := range list.Items {
		path := filepath.Clean(wt.Path)
		isMain := path == filepath.Clean(mainDir)
		item := SessionWorktreeItem{
			Path:       path,
			Branch:     strings.TrimSpace(wt.Branch),
			Head:       strings.TrimSpace(wt.Head),
			IsMain:     isMain,
			CurrentCwd: path == currentPath,
			Owners:     ownersByPath[path],
		}
		if st, stErr := os.Stat(path); stErr == nil {
			item.LastActiveAt = st.ModTime().UTC().Format(time.RFC3339)
		}
		if item.Owners == nil {
			item.Owners = []SessionWorktreeOwner{}
		}
		// 只要这个 worktree 被任何看板任务会话占用，就归任务生命周期管 —— 会话面板
		// 关闭它会和任务状态脱节，一律拒绝。
		for _, owner := range item.Owners {
			if taskOwnedSessionKey(metas, owner.SessionKey) {
				item.OwnedByTask = true
				break
			}
		}
		if !isMain {
			if st, sErr := gitview.InspectStatus(ctx, path); sErr == nil {
				item.Dirty = st.DirtyCount > 0
			}
			if item.Branch != "" {
				if merged, mErr := gitview.BranchMergedInto(ctx, mainDir, item.Branch, targetBranch); mErr == nil {
					item.Merged = merged
				}
				if feasible, fErr := gitview.CanMergeCleanly(ctx, mainDir, item.Branch, targetBranch); fErr == nil {
					item.Mergeable = feasible.Clean
					if !feasible.Clean {
						item.BlockedReason = feasible.Reason
					}
				}
			} else {
				item.BlockedReason = "detached HEAD"
			}
		}
		if item.CurrentCwd && !isMain {
			state.CwdIsWorktree = true
			state.CwdBranch = item.Branch
		}
		state.Worktrees = append(state.Worktrees, item)
	}
	return state, nil
}

// worktreeOwners 扫一遍会话元数据，按 worktree 路径归类使用者。
// 用 ListMetas（含归档）而不是 List（默认排除归档）：归档会话仍可能占着一个 worktree，
// 漏掉它就会让 close 误判「无人占用」。
func worktreeOwners(metas []*session.Session, pool *agent.Pool) map[string][]SessionWorktreeOwner {
	out := make(map[string][]SessionWorktreeOwner)
	for _, m := range metas {
		if m == nil {
			continue
		}
		var paths []string
		if p := strings.TrimSpace(m.WorkDir); p != "" {
			paths = append(paths, filepath.Clean(p))
		}
		if m.RelatedWorktree != nil {
			if p := strings.TrimSpace(m.RelatedWorktree.Path); p != "" {
				paths = append(paths, filepath.Clean(p))
			}
		}
		seen := make(map[string]struct{}, len(paths))
		for _, p := range paths {
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			running := false
			if pool != nil {
				running = pool.HasActiveUse(agentPoolSessionKey(m.Key, session.InferAgentFromSession(m)))
			}
			out[p] = append(out[p], SessionWorktreeOwner{SessionKey: m.Key, Name: m.Name, Running: running})
		}
	}
	return out
}

func taskOwnedSessionKey(metas []*session.Session, key string) bool {
	for _, m := range metas {
		if m != nil && m.Key == key {
			return strings.TrimSpace(m.TaskID) != ""
		}
	}
	return false
}

// findWorktree 在仓库的 worktree 集合里按清洗后的绝对路径精确查找。
// `git worktree list` 会包含主 checkout，所以这里必须把 IsMain 算出来 —— 调用方
// 的「不能关闭/合并主 checkout」守卫依赖它；漏标会让主仓库目录通过守卫。
func (s *Service) findWorktree(ctx context.Context, root fs.RootInfo, target string) (SessionWorktreeItem, error) {
	list, err := gitview.ListWorktrees(ctx, root.RootPath)
	if err != nil {
		return SessionWorktreeItem{}, err
	}
	mainDir, _ := gitview.MainCheckoutPath(ctx, root.RootPath)
	if strings.TrimSpace(mainDir) == "" {
		mainDir = root.RootPath
	}
	mainDir = filepath.Clean(mainDir)
	for _, wt := range list.Items {
		if filepath.Clean(wt.Path) == target {
			return SessionWorktreeItem{
				Path:   filepath.Clean(wt.Path),
				Branch: strings.TrimSpace(wt.Branch),
				Head:   strings.TrimSpace(wt.Head),
				IsMain: filepath.Clean(wt.Path) == mainDir,
			}, nil
		}
	}
	return SessionWorktreeItem{}, fmt.Errorf("目标不是本仓库的 worktree：%s", target)
}

// worktreeManifest 是 buildWorktreeState 里那份「路径 → 项」的索引，供 close 复用占用/分支判定。
func (s *Service) worktreeManifest(ctx context.Context, root fs.RootInfo, sess *session.Session) (map[string]*SessionWorktreeItem, error) {
	state, err := s.buildWorktreeState(ctx, root, sess)
	if err != nil {
		return nil, err
	}
	manifest := make(map[string]*SessionWorktreeItem, len(state.Worktrees))
	for i := range state.Worktrees {
		item := state.Worktrees[i]
		manifest[filepath.Clean(item.Path)] = &item
	}
	return manifest, nil
}

func (s *Service) mainBranchOf(ctx context.Context, mainDir string) string {
	if branch, err := gitview.CurrentBranch(ctx, mainDir); err == nil && strings.TrimSpace(branch) != "" {
		return strings.TrimSpace(branch)
	}
	return "main"
}

func sessionDirOf(sess *session.Session) string {
	dir := strings.TrimSpace(session.RuntimeRootPath(sess))
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}
