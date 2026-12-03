package usecase

import (
	"context"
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
