package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"mindfs/server/internal/gitview"
)

// worktree 收尾：把一个任务在 linked worktree 里的活合回主 checkout，然后拆掉
// worktree 和分支。这是 wt-finish.sh 那套编排的**服务端那一半**（commit / remove /
// prune / branch -d 都已经在 mindfs 里建好了，缺的是把它们串成一次收尾）。
//
// 刻意不做的两件事（脚本侧才有意义，服务端做不了）：
//   - 自动 commit：worktree 里可能有 agent 的半成品中间态，无脑 commit 等于把垃圾
//     写进历史。走独立的 commit 接口，用户看到内容再点。
//   - repoint：第一步是 pool.Close，会杀掉正在调的 agent 进程，调用方永远看不到
//     成功与否 —— 这条只有脚本能做（见 ~/.claude/skills/worktree-finish）。
//
// 顺序不可换：**先合后拆**。反过来会先把分支删掉，合的就不是那份活。

// FinishWorktreeInput 是一次收尾的请求。
type FinishWorktreeInput struct {
	RootID string
	TaskID string
	// Target 是接收合并的分支，空 → "main"。
	Target string
	// DeleteBranch 拆完 worktree 后是否删掉它那个分支。
	// 只对「已合并」的分支有效（gitview.DeleteBranch 用的是 `branch -d`）。
	DeleteBranch bool
	// PruneOrphans 拆完之后扫一遍 .worktree/，把 git 不认、但磁盘上还在的残留
	// 目录列出来。**只列不删**——非空目录里可能是人放的东西。
	PruneOrphans bool
}

// FinishWorktreeConflict 是「合并撞上冲突」的对外形态，**不吞**。
//
// 用一个独立类型而不是把文件列表塞进 error 字符串：前端要按「冲突 / 别的原因」
// 两种形态分别渲染（前者给可点的文件清单和人工处理说明，后者只给一句报错），
// 从字符串里解析文件名迟早会散。
type FinishWorktreeConflict struct {
	// ConflictFiles 是 UU/AA 那些文件。
	ConflictFiles []string `json:"conflict_files"`
	// Output 是 git 自己的原话。
	Output string `json:"output,omitempty"`
}

func (e *FinishWorktreeConflict) Error() string {
	// 清单**不进句子**：它本来就在 ConflictFiles 里给 UI 列表渲染，句子里再拼一遍
	// 是同一份东西出现两次。三十个文件拼成一句读不完的话，等于没说。
	return "合并撞上冲突，需人工处理"
}

func (e *FinishWorktreeConflict) Unwrap() error { return gitview.ErrMergeConflict }

// FinishWorktreeDirty 是「主 checkout 有未提交改动」的对外形态。
//
// 与 FinishWorktreeConflict 并列而不是共用一个类型：冲突要列文件让用户去解，
// 这个是让用户先处理自己的改动。混成一个类型的话 UI 只能靠猜来分流。
type FinishWorktreeDirty struct {
	Files []string
}

func (e *FinishWorktreeDirty) Error() string {
	// 清单**不进句子**：它走 dirty_files 给 UI 列表渲染。三十个文件拼成一句读不完
	// 的话，等于没说（2026-10-07 用户实测）。
	return "主 checkout 有未提交改动，先提交或暂存后再收尾"
}

func (e *FinishWorktreeDirty) Unwrap() error { return gitview.ErrMergeDirty }

// FinishWorktreeUserChanges 是「合并已成功、但 worktree 里还有用户没提交的东西」的
// 对外形态。
//
// 与 FinishWorktreeDirty 并列：那个是主 checkout 不干净、合并还没做；这个是 worktree
// 自己不干净、合并已经做完了。下一步一样（先提交/暂存），但「活合了没有」是两回事，
// 所以分开报 —— 用户看到前者会以为白干了一场，看到后者知道代码已经在主干里。
type FinishWorktreeUserChanges struct {
	Files []string
}

func (e *FinishWorktreeUserChanges) Error() string {
	// 清单走 user_changes。文案必须点明「合并已成功」，否则用户看到「收尾失败」
	// 会以为白干了一场 —— 而实际上代码已经在主干里了。
	return "合并已成功，但 worktree 里还有没提交的东西，先提交或暂存后再收尾"
}

func (e *FinishWorktreeUserChanges) Unwrap() error { return gitview.ErrMergeUncommitted }

// FinishWorktreeResult 是一次收尾的结果。
type FinishWorktreeResult struct {
	Task Task `json:"task"`
	// Merged=false 表示源分支已经是 target 的祖先（重复收尾，或改动本来就在 main 上）。
	Merged bool   `json:"merged"`
	Commit string `json:"commit,omitempty"`
	// WorktreeRemoved=false 表示目录本来就不在了（已删或从没建成），不是失败。
	WorktreeRemoved bool `json:"worktree_removed"`
	// BranchDeleted=false 表示跳过删分支、未合并被 git 拒绝、或分支已不存在。
	BranchDeleted bool `json:"branch_deleted"`
	// BranchSkipReason 解释 BranchDeleted=false 的原因（给用户看的，不靠猜）。
	BranchSkipReason string `json:"branch_skip_reason,omitempty"`
	// WorktreeDirRemoved 表示目录**本体**（含 git 不跟踪的 .mindfs/ .omc/ .claude/）
	// 有没有被整个删掉。收尾的语义是「这个目录不再需要」，所以 git 拆完之后还会
	// 把目录删干净，而不是留一个空壳。
	WorktreeDirRemoved bool `json:"worktree_dir_removed"`
	// DirRemoveReason 解释 WorktreeDirRemoved=false 的原因（给用户看的，不靠猜）。
	DirRemoveReason string `json:"dir_remove_reason,omitempty"`
	// RemovedOrphans 是顺手删掉的空壳孤儿目录（里面只剩 .mindfs/ .omc/ .claude/）。
	// 报出来是为了让「它删了什么」可见。
	RemovedOrphans []string `json:"removed_orphans,omitempty"`
	// MigratedUploads 是从 worktree 的 .mindfs/upload/ 搬回主 checkout 的附件
	// （相对 upload/ 的路径）。拆目录前必须搬，否则用户在 worktree 会话里传的文件
	// 会跟着消失。
	MigratedUploads []string `json:"migrated_uploads,omitempty"`
	// Orphans 是 .worktree/ 下**还留着**的残留目录（PruneOrphans 开着才有）。
	// 只剩工具状态目录的空壳会被自动删掉（见 RemovedOrphans），剩下的只列不删 ——
	// 里面可能有别的任务正在用的东西。
	Orphans []gitview.OrphanWorktreeDir `json:"orphans,omitempty"`
	// CleanedLeftovers 是收尾为拆目录而清掉的工具状态目录（.claude/ .omc/ .mindfs/）。
	// 报出来是为了让「它删了什么」可见 —— 静默删目录是最不该有的那种自动化。
	CleanedLeftovers []string `json:"cleaned_leftovers,omitempty"`
	// ReferenceReleased 表示这次收尾只是**解绑**：同一个 worktree 还有别的任务在用，
	// 没合并、没拆目录，真正的收尾留给最后一个持有者（用户 2026-10-26 定的口径）。
	ReferenceReleased bool `json:"reference_released,omitempty"`
	// RemainingReferences 是解绑后还剩几个任务钉在那棵树上（ReferenceReleased 时才非零）。
	RemainingReferences int `json:"remaining_references,omitempty"`
	// SessionsMoved 是收尾成功后搬回主 checkout 的相关会话数。
	// 收尾把 worktree 目录删了，会话的 cwd 也就没了：不搬走，下一次对话就是
	// 「invalid working directory」。所有成功路径都该搬，不能只在某一条 HTTP 路径上搬。
	SessionsMoved int `json:"sessions_moved,omitempty"`
	// SessionWarnings 是搬不动的会话及原因。搬移不阻断清场（代码已经在主干里了），
	// 但必须报出来，否则用户只会看到会话莫名其妙用不了。
	SessionWarnings []string `json:"session_warnings,omitempty"`
}

// ErrWorktreeAbsent 表示任务记录的 worktree 路径已经为空：要么从没建过，
// 要么另一个收尾流程已经清完了归属。对「收尾」这个语义来说后者是成功而不是失败，
// 调用方要靠 errors.Is 把它与真正的收尾失败区分开。
var ErrWorktreeAbsent = errors.New("该任务还没有 worktree")

// FinishTaskWorktree 收尾一个任务在 worktree 里的活：搬走附件 → 合回主 checkout →
// 拆 worktree → 删目录本体 → 删分支 → 清残留。
//
// 合不拢就**停在冲突态**并把冲突文件报上去（用户定的口径），不自动 abort：
// 解到一半的取舍连同 MERGE_MSG 一起丢掉，用户得从头再来。worktree 和分支此时都
// 还在，什么都没丢。
func (s *Service) FinishTaskWorktree(ctx context.Context, in FinishWorktreeInput) (FinishWorktreeResult, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return FinishWorktreeResult{}, err
	}
	if !task.CreateWorktree {
		return FinishWorktreeResult{}, ErrWorktreeAbsent
	}
	worktreePath, branch, _, err := resolveTaskWorktreeTarget(ctx, store, task)
	if err != nil {
		return FinishWorktreeResult{}, err
	}
	if worktreePath == "" {
		// 还没建树（首段还是 user 段时路径本来就空），不是失效状态。
		return FinishWorktreeResult{}, ErrWorktreeAbsent
	}
	if err := adoptResolvedWorktreeBinding(ctx, store, &task, worktreePath, branch); err != nil {
		return FinishWorktreeResult{}, err
	}
	// 正在跑的段必须在**动 git 之前**拦下。这是收尾里唯一会改写历史 + 删目录的动作，
	// 而 agent 的 cwd 就在那个 worktree 里：合到一半把目录拆了，agent 后续的
	// git commit 要么失败，要么在别处落一份主 checkout 看不到的提交。
	//
	// 判据是**段**状态而不是 task.status：task.status 在 agent 段跑起来之后才变
	// running，而 stage run 更早一步就 running 了 —— 只看 task.status 会漏掉
	// 「刚启动、还没改到 status」那个窗口，那正是最容易出事的时刻。
	if err := s.assertNotRunning(ctx, store, task); err != nil {
		return FinishWorktreeResult{}, err
	}
	// 独占收尾权：从这里到拆完都挡住新的执行体。
	// assertNotRunning 查的是**落库的**段状态，而 acquireTaskFinish 查的是**在跑的**
	// 执行体 —— 两者查的不是一回事（agent 刚起、状态还没落库时只有一个查得到），
	// 顺序上先查状态再抢锁：抢到锁之后不会有新的执行体插进来，剩下的只是把状态
	// 的判定收窄到「此刻确实没有在跑」。
	release, err := s.acquireTaskFinish(in.RootID, in.TaskID)
	if err != nil {
		return FinishWorktreeResult{}, err
	}
	defer release()
	if err := s.assertNotRunning(ctx, store, task); err != nil {
		return FinishWorktreeResult{}, err
	}
	mainDir, err := s.taskWorktreeMainDir(ctx, in.RootID)
	if err != nil {
		return FinishWorktreeResult{}, err
	}
	// 源分支从任务记录里取，不从 worktree 的 cwd 猜：worktree 可能已经被手工 checkout
	// 到别的分支上，而任务记的是它当初建树时定的那个。
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = strings.TrimSpace(task.WorktreeBranch)
	}
	if branch == "" {
		branch = worktreeDirName(worktreePath)
	}
	target := strings.TrimSpace(in.Target)
	if target == "" {
		target = "main"
	}

	result := FinishWorktreeResult{Task: task}

	// ── 0. 共享 worktree：还有别人在用就只解绑 ──
	// 必须在 assertWorktreeMatches / MergeBranch **之前**：那两步会替兄弟任务
	// 合并并拆掉它正在用的目录。用户 2026-10-26 定的口径是引用计数 —— 非最后一个
	// 只解绑，最后一个才合并/拆除。
	//
	// 查询失败不拦：读不到计数时落回原来的完整收尾（宁可做多，不可假装解绑成功
	// 而让任务继续钉着一棵没人管的树）。
	if refs, refErr := store.WorktreeReferenceCount(ctx, worktreePath, task.ID); refErr == nil && refs > 0 {
		if err := closeTaskWorktreeEntries(ctx, store, task.ID, worktreePath, branch, ""); err != nil {
			return result, err
		}
		if err := store.ClearWorktreeRefs(ctx, task.ID); err != nil {
			return result, err
		}
		fresh, err := store.GetTask(ctx, task.ID)
		if err != nil {
			return result, err
		}
		result.Task = fresh
		result.ReferenceReleased = true
		result.RemainingReferences = refs
		if detail, err := store.GetDetail(ctx, task.ID); err == nil && s.Runner != nil {
			s.Runner.TaskUpdated(task.RootID, detail)
		}
		return result, nil
	}

	// 拆 worktree 之前核对身份：任务记的是「建树时那个目录 + 那个分支」，而目录
	// 可能被手工 checkout 到别的分支、或被别的流程挪作他用。不核对就拆，拆掉的
	// 是别人的活 —— 而且分支已经合过了，事后看不出来。
	if err := s.assertWorktreeMatches(ctx, mainDir, worktreePath, branch); err != nil {
		return result, err
	}

	// ── 1. 合并 ──
	// 收尾会和 workflow 节点的自动合并同时改写主 checkout；两者必须共用
	// 物理工作树 gate，否则 checkout/merge 会交错到对方的 HEAD 上。
	releaseGate, err := s.AcquireNodeWriter(ctx, mainDir, target)
	if err != nil {
		return result, err
	}
	defer releaseGate()
	merged, err := gitview.MergeBranch(ctx, gitview.MergeOptions{
		Source:       branch,
		Target:       target,
		MainDir:      mainDir,
		WorktreePath: worktreePath,
	})
	if err != nil {
		// 冲突原样上抛，并且挂到任务上：合并现在停在主 checkout 的 MERGE_HEAD，
		// 这是「仓库待人工处理」的状态，必须让人看见。
		var conflict gitview.MergeConflict
		if errors.As(err, &conflict) {
			asConflict := &FinishWorktreeConflict{
				ConflictFiles: conflict.ConflictFiles,
				Output:        conflict.Output,
			}
			_ = s.recordTaskError(ctx, store, task, asConflict.Error())
			return result, asConflict
		}
		var dirty *gitview.MainCheckoutDirtyError
		if errors.As(err, &dirty) {
			return result, &FinishWorktreeDirty{Files: dirty.Files}
		}
		return result, err
	}
	result.Merged = merged.Merged
	result.Commit = merged.Commit

	// ── 1b. 搬走附件 ──
	// 必须在拆目录**之前**：上传落在 <worktree>/.mindfs/upload/，而那个目录马上要被
	// 整个删掉。只搬 upload/ —— 会话库/任务库的权威副本本来就在主 checkout。
	migrated, migrateErr := gitview.MigrateWorktreeUploads(worktreePath, mainDir)
	if migrateErr != nil {
		// 合并已经成功了，这时报错会让一次成功的收尾显示成失败。但也不能静默
		// 继续拆目录 —— 那等于替用户决定「附件不要了」。所以停下来让人看一眼。
		return result, fmt.Errorf(
			"合并已成功，但搬移 worktree 里上传的附件失败，不敢继续拆目录（先手工看一眼 %s）：%w",
			filepath.Join(worktreePath, ".mindfs", "upload"), migrateErr)
	}
	result.MigratedUploads = migrated

	// ── 2. 拆 worktree ──
	// 合完了才拆。判据是「git 还认不认这个 worktree」而不是「目录在不在」：
	// `worktree remove --force` 之后目录可能还留着（里面有 git 不跟踪的 .mindfs/
	// 会话库），那种目录已经拆过了，再拆一次会拿到 "current root is not a git
	// worktree"，把一次成功的收尾报成失败。目录压根不在则同样是已拆过（幂等）。
	if isWT, wtErr := gitview.IsWorktree(worktreePath); wtErr == nil && isWT {
		// 先分清「挡住拆除的是工具产物还是用户的活」，再决定动不动手。
		// 2026-10-02 端到端实测：不拆这一步，收尾会被**自己产生的** .claude/ 和
		// .omc/ 挡住 —— agent 在收尾段里跑完留下的目录，下一步要拆的就是它。
		// mindfs 自己的仓库靠 .gitignore 躲过了这一劫，但要管的是用户任意仓库，
		// 那里不会有我们的忽略条目。
		blockers, bErr := gitview.ClassifyWorktreeRemoveBlockers(ctx, worktreePath)
		if bErr != nil {
			return result, fmt.Errorf(
				"合并已成功，但拆除 worktree 失败：读不了 %s 的 git 状态，不敢替你清理，先手工看一眼：%w",
				worktreePath, bErr)
		}
		if len(blockers.UserChanges) > 0 {
			// 用户的活一律不动。这是唯一必须停下来的情形。
			return result, &FinishWorktreeUserChanges{Files: blockers.UserChanges}
		}
		if len(blockers.AgentLeftovers) > 0 {
			// 只有工具产物：清掉再拆。删不掉也不拦（可能有会话正在写），
			// 让 git 去报它自己的话。
			result.CleanedLeftovers = gitview.CleanupAgentLeftovers(worktreePath, blockers.AgentLeftovers)
		}
		if err := gitview.RemoveWorktree(ctx, worktreePath); err != nil {
			// 到这儿还失败，剩下的原因就不是「有未提交改动」了 —— 判据已经排除了。
			// 原样透出 git 的话，不替用户猜。
			// 不 --force：--force 删掉的正是那些未提交内容，替用户决定丢不丢他的活不行。
			return result, fmt.Errorf(
				"合并已成功，但拆除 worktree 失败：%w", err)
		}
		result.WorktreeRemoved = true
	}

	// ── 2b. 删目录本体 ──
	// git 拆完之后目录里可能还留着东西（git 不跟踪的 .mindfs/ .omc/ .claude/），
	// 或者 git 早就忘了它、只剩一个空壳。留着只会让 .worktree/ 越积越多。
	//
	// 删不掉不判失败：合并、拆 worktree、删分支都已经成了，为「目录没删干净」把
	// 整次收尾报成失败只会让用户以为白干了一场。原因照样报出来。
	if removedDir, dirErr := gitview.RemoveWorktreeDir(worktreePath); dirErr != nil {
		result.DirRemoveReason = dirErr.Error()
	} else if removedDir {
		result.WorktreeDirRemoved = true
	}

	// ── 2c. 把相关会话搬回主 checkout ──
	// 目录已经拆了，会话的 cwd 随之消失；不搬走，下一轮对话就是
	// 「invalid working directory」。这一步必须在这里做而不是某一条 HTTP 路径上：
	// 自动收尾、Router 收尾、直接收尾接口都走 FinishTaskWorktree，只有这里能覆盖全部。
	// 搬移失败不阻断清场（代码已经在主干里了），但要报出来。
	s.mu.Lock()
	mover := s.worktreeSessionsMover
	s.mu.Unlock()
	if mover != nil {
		moved, warnings := mover(ctx, in.RootID, task.ID, worktreePath)
		result.SessionsMoved = moved
		result.SessionWarnings = warnings
		for _, warning := range warnings {
			log.Printf("[kanban/finish] session move warning root=%s task=%s: %s", in.RootID, task.ID, warning)
		}
	}

	// ── 3. 删分支 ──
	// 只在用户点名要删时才删，且用的是 `branch -d`：未合并时 git 自己会拒绝并说明
	// 原因。收尾最坏的情况是默默丢提交，宁可停下来。
	if in.DeleteBranch {
		if err := gitview.DeleteBranch(ctx, mainDir, branch); err != nil {
			// 「分支本来就不在了」不是问题：重复收尾时必然走到这，而 git 的原话是
			// `error: branch 'task-7' not found.` —— 直接透出去的话，一次成功的收尾
			// 会显示成一条红色报错。留空理由，前端就不渲染那行警告。
			if !strings.Contains(strings.ToLower(err.Error()), "not found") {
				result.BranchSkipReason = err.Error()
			}
		} else {
			result.BranchDeleted = true
		}
	} else {
		result.BranchSkipReason = "未请求删除分支"
	}

	// ── 4. 清任务侧归属 ──
	// 与 finishTask 保留 worktree_path 的语义不冲突：那是「目录还在就别擦历史」，
	// 这里是「已经显式收尾了，任务还钉着一个不存在的目录就是纯陈旧状态」。
	// 前端 relatedWorktree 是任务优先（App.tsx），留着会让 git 面板去展开死目录。
	//
	// 列级 UPDATE（见 TaskStore.ClearWorktreeRefs）：上面那几步 git 命令要跑好几秒，
	// 期间 agent 那边可能已经把 aux 标记（has_plan/has_todos/session_error）或
	// worktree 归属写进库了。整行写回那份开头取的快照，会把这些并发写入一起覆盖掉 ——
	// 症状是「agent 明明报过 plan，任务上却什么都没有」。
	if err := closeTaskWorktreeEntries(ctx, store, task.ID, worktreePath, branch, result.Commit); err != nil {
		return result, err
	}
	if err := store.ClearWorktreeRefs(ctx, task.ID); err != nil {
		return result, err
	}
	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return result, err
	}
	result.Task = fresh

	// ── 5. 列残留 ──
	// 只列不删：`git worktree remove` / `worktree prune` 只清 git 的元数据和源码，
	// 目录里 git 完全不跟踪的东西（.mindfs/ 会话库、.claude/、.omc/）还在。
	// 删不删由用户看完内容再决定。
	if in.PruneOrphans {
		// 先删「里面只剩工具状态目录」的空壳，再列剩下的。
		// 顺序有讲究：先列再删的话，被删掉的那几个也会出现在 Orphans 里，
		// 用户看到「残留目录」却找不到它，只会以为界面在骗人。
		removed, err := gitview.RemoveToolStateOnlyOrphanDirs(ctx, mainDir)
		if err != nil {
			return result, err
		}
		result.RemovedOrphans = removed
		orphans, err := gitview.PruneOrphanDirs(ctx, mainDir)
		if err != nil {
			return result, err
		}
		result.Orphans = orphans
	}

	if detail, err := store.GetDetail(ctx, task.ID); err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(task.RootID, detail)
	}
	return result, nil
}

// closeTaskWorktreeEntries 在收尾完成后关闭任务在注册表里的活动归属行。
// 没有注册表行的老数据不受影响；只关闭路径/分支匹配本次处理的项，避免把同一任务
// 其他仍活动的树误标为 closed。
func closeTaskWorktreeEntries(ctx context.Context, store *TaskStore, taskID, path, branch, mergedCommit string) error {
	entries, err := store.ListActiveWorktreeEntries(ctx, taskID)
	if err != nil {
		return err
	}
	path = strings.TrimSpace(path)
	branch = strings.TrimSpace(branch)
	for _, entry := range entries {
		entryPath := strings.TrimSpace(entry.Path)
		entryBranch := strings.TrimSpace(entry.Branch)
		if (path == "" || entryPath != path) && (branch == "" || entryBranch != branch) {
			continue
		}
		if _, err := store.UpdateWorktreeEntryState(ctx, taskID, entry.WorktreeID, WorktreeStateClosed, strings.TrimSpace(mergedCommit), nil, ""); err != nil {
			return err
		}
	}
	return nil
}

// assertWorktreeMatches 核对任务记的 worktree 目录仍然挂在那个分支上。
//
// 只在**要拆它**的时候才需要——目录不在 git 登记里（已拆）就随它去，那是幂等；
// 登记在但分支不是任务记的那个，说明有人手工 checkout 过或路径被复用，这时拆掉
// 的是别人的活，必须停下来。
