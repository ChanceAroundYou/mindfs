package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// worktree 收尾的 agent 那一半：让任务会话自己 commit + merge，服务端接着清场。
//
// 为什么不直接一键收尾：agent 的活没 commit 时，服务端拿着工作树去 merge 等于白干
// （合了个空）；有未提交改动时 `git worktree remove` 又会拒绝，卡在「合并已完成但拆不掉」。
// commit 哪些文件是成品、哪些是半成品，只有 agent 知道 —— wt-finish.sh 也是这个分工
// （它把 commit 交给 agent 自己，只把「拆 worktree / 删分支」留给自己做）。
//
// 对话模型下这就是**一轮普通回合**：不追加任何阶段，也不写 StageRun。是否收尾
// 完成只按 Git 事实和注册表归属判断，不依赖固定文本标记。

// finishTurnPromptTemplate 是收尾回合给 agent 的指令。
//
// 命令一律用「」包起来而不是反引号：本串是 Go 原始字符串（反引号本身是定界符），
// 再用反引号就得层层转义，可读性会烂掉。
//
// 刻意不在 prompt 里塞 worktree / 主 checkout 的绝对路径：让 agent 自己
// 「git worktree list」找主 checkout 更可靠 —— 那是 git 的权威答案，不会因为
// 路径推断错了而合到别的地方。
const finishTurnPromptTemplate = `这一轮是 worktree 收尾：把本 worktree 里的活提交并合并回主干。

你现在位于一个 git linked worktree 内。按顺序做完下面几步：

1. 先搞清楚自己在哪：跑「git worktree list」和「git status」，确认当前 worktree 路径，
   以及主干仓库（列表里路径最短的那个通常是主 checkout，但要自己核对它的分支名
   是不是 main，不要凭猜）。

2. 看清楚要提交什么：「git status --porcelain」和「git diff」。只提交**这个任务真正
   做出来的成品改动**。以下两类绝不提交：
   - 构建产物与依赖目录：node_modules/、dist/、build/、*.log、*.tmp、*.swp、.env 及其变体
   - mindfs 自己的状态目录（.mindfs/ 等）与本地临时文件

3. 有需要提交的内容时，**显式列出文件路径**再提交（不要用「git add -A」或「git add .」）：
   「git add -- <路径1> <路径2> ...」然后「git commit -m "<type>: <简短描述>"」，
   type 用 Conventional Commits（feat / fix / refactor / docs / test / chore / perf / ci）。
   一个文件都没有要提交（「git status」干净）就跳过这步，别造空提交。

4. 合并到主干：先切到主 checkout 目录、切到 main，再把本 worktree 所在分支合进去，
   典型做法是「git -C <主checkout路径> checkout main」之后
   「git -C <主checkout路径> merge --no-ff <本分支名>」。
   合并提交信息里用单引号包住分支名，避免和命令行的双引号打架。

   先跑一次「git -C <主checkout路径> merge-base --is-ancestor <本分支名> main」：
   返回 0 就说明改动全在主干里了（服务端多半已经替你合过），**跳过合并**直接进
   第 5 步 —— 再合一次只会多出一个 "Already up to date" 的空提交。

5. 收尾阶段到此为止：**不要**自己执行「git worktree remove」、「git worktree prune」
   或「git branch -d / -D」。拆目录、删分支、把这个会话搬回主 checkout 由 mindfs
   服务端接着做 —— 你去做会和服务端抢同一个目录。

遇到下列情况**停下来问用户**，不要自己拍板：
- 合并撞上冲突（CONFLICT / MERGE_HEAD 仍存在）：说明哪些文件冲突、你倾向怎么合，
  然后直接结束这一轮。用户会在 mindfs 里看到并处理。
- 主 checkout 有未提交改动，**而且和本分支要合的东西有重叠**：合并会覆盖它，
  先报给用户。
  不重叠时（典型：别人留下的未跟踪文件，分支根本不碰那些路径）**照常合** ——
  git 自己会拦下真会覆盖的情况（"untracked working tree files would be
  overwritten by merge"），那时再按上面那条冲突处理。
- 不确定某个改动该不该进仓库、或者提交信息拿不准：问，不要猜。

顺利做完（或者本来就没什么可提交、且已经在主干里了）之后，报告你实际做了什么
（提交了哪些文件、合并到哪个提交）。`

// finishTurnDoneMarker 只保留给旧数据读取，不再作为收尾完成判据；完成与否一律
// 看 Git 事实（分支是否已并入 main、工作树是否干净、目录/注册表归属）。
const finishTurnDoneMarker = "[WORKTREE-FINISH-DONE]"

// BeginFinishInput 是一次「发起收尾」的请求。
type BeginFinishInput struct {
	RootID string
	TaskID string
}

// BeginFinishWorktree 给任务发起一轮收尾回合（普通对话，不追加阶段）。
//
// 与 FinishTaskWorktree 的分工：那个是**清场**（合并 → 拆目录 → 删分支 → 清归属），
// 不碰未提交的活；这个是**发起**收尾流程 —— 复用最后一个相关执行节点的会话，让
// 同一个 agent 接着把活提交合并掉。收尾不创建新的 Runflow / RunflowNode，也不依赖固定
// 文本标记：是否完成由 Git 事实和注册表归属决定。
func (s *Service) BeginFinishWorktree(ctx context.Context, in BeginFinishInput) (TaskDetail, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}
	if !task.CreateWorktree {
		return TaskDetail{}, ErrWorktreeAbsent
	}
	worktreePath, branch, _, err := resolveTaskWorktreeTarget(ctx, store, task)
	if err != nil {
		return TaskDetail{}, err
	}
	if worktreePath == "" {
		return TaskDetail{}, ErrWorktreeAbsent
	}
	if !worktreeDirUsable(worktreePath) {
		return TaskDetail{}, errors.New("worktree 已不存在（" + worktreePath + "），点「重建 worktree」恢复后再执行")
	}
	if _, statErr := os.Stat(filepath.Join(worktreePath, ".git")); statErr != nil {
		return TaskDetail{}, errors.New("worktree 目录里没有 .git，不能作为 Git 工作树收尾（" + worktreePath + "）")
	}
	if err := adoptResolvedWorktreeBinding(ctx, store, &task, worktreePath, branch); err != nil {
		return TaskDetail{}, err
	}
	if err := s.assertNotRunning(ctx, store, task); err != nil {
		return TaskDetail{}, err
	}
	runner := s.workflowNodeRunner()
	if runner == nil {
		return TaskDetail{}, errors.New("收尾执行端口未配置，无法发起收尾回合")
	}
	release, err := s.acquireTaskFinish(in.RootID, in.TaskID)
	if err != nil {
		return TaskDetail{}, err
	}

	sessionKey, err := s.finishWorktreeSessionKey(ctx, store, task)
	if err != nil {
		release()
		return TaskDetail{}, err
	}
	node := builtinWorkflowGraph(TurnSelection{}, finishTurnPromptTemplate).Nodes[0]
	exec := WorkflowNodeExecution{
		RootID:          task.RootID,
		RuntimeRootPath: worktreePath,
		Task:            task,
		Node:            node,
		RunflowNode: RunflowNode{
			NodeID:     node.ID,
			SessionKey: sessionKey,
		},
		BoundSessionKey: sessionKey,
		Prompt:          finishTurnPromptTemplate,
		Profile:         WorkflowNodeAgentProfileOf(node),
	}
	// 先同步验证会话绑定：绑定指向已不存在的会话时报明确错误，绝不偷偷新建。
	ensuredKey, err := runner.EnsureWorkflowNodeSession(ctx, exec)
	if err != nil {
		release()
		return TaskDetail{}, err
	}
	if strings.TrimSpace(ensuredKey) == "" {
		release()
		return TaskDetail{}, errors.New("收尾会话绑定为空，无法复用已有执行会话")
	}
	if strings.TrimSpace(ensuredKey) != sessionKey {
		release()
		return TaskDetail{}, errors.New("收尾会话被改绑到新会话（" + strings.TrimSpace(ensuredKey) + "），拒绝静默新建；请修复原会话后重试")
	}
	exec.RunflowNode.SessionKey = ensuredKey

	go s.runFinishTurn(context.WithoutCancel(ctx), in.RootID, task, exec, release)
	return store.GetDetail(ctx, task.ID)
}

// finishWorktreeSessionKey 选收尾复用的会话：优先最后一个相关执行节点的当前
// Session，其次任务主会话；都没有时显式报错，不生成新会话。
func (s *Service) finishWorktreeSessionKey(ctx context.Context, store *TaskStore, task Task) (string, error) {
	if node, ok, err := store.LatestWorkflowWorkerSession(ctx, task.ID); err != nil {
		return "", err
	} else if ok && strings.TrimSpace(node.SessionKey) != "" {
		return strings.TrimSpace(node.SessionKey), nil
	}
	if key := strings.TrimSpace(task.MainSessionKey); key != "" {
		return key, nil
	}
	return "", errors.New("该任务没有可复用的执行会话：请先完成一轮对话或节点执行；原会话不可用时请修复原会话后重试")
}

// runFinishTurn 直接经 WorkflowNodeRunner 在既有会话里跑收尾回合，不创建收尾
// 专用 Runflow / RunflowNode。结果先看 Git 事实：即使 runner 返回错误或文本丢失（502），
// 只要分支已经合并且工作树干净，仍按成功结算；反过来 runner 自称完成但 Git 事实
// 没完成，必须判失败。
func (s *Service) runFinishTurn(ctx context.Context, rootID string, task Task, exec WorkflowNodeExecution, release func()) {
	runner := s.workflowNodeRunner()
	var result WorkflowNodeResult
	var runErr error
	if runner == nil {
		runErr = errors.New("收尾执行端口未配置")
	} else {
		result, runErr = runner.RunWorkflowNode(ctx, exec)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		release()
		return
	}
	current, err := store.GetTask(ctx, task.ID)
	if err != nil {
		current = task
	}
	facts, factsErr := s.inspectWorktreeFinishFacts(ctx, store, current)
	if factsErr == nil && facts.Finished {
		release()
		s.mu.Lock()
		fn := s.finishTurnDone
		s.mu.Unlock()
		if fn == nil {
			s.RecordFinishOutcome(ctx, rootID, task.ID, true, "")
			return
		}
		go fn(rootID, task.ID, true)
		return
	}

	var reasons []string
	if factsErr != nil {
		reasons = append(reasons, "核对 worktree Git 事实失败："+factsErr.Error())
	} else if strings.TrimSpace(facts.Reason) != "" {
		reasons = append(reasons, "Git 事实未完成："+strings.TrimSpace(facts.Reason))
	}
	if runErr != nil {
		reasons = append(reasons, "收尾回合执行失败："+runErr.Error())
	} else if result.Outcome != WorkflowNodeDone {
		summary := strings.TrimSpace(workflowNodeResultSummary(result))
		if summary != "" {
			reasons = append(reasons, "收尾回合结果为 "+string(result.Outcome)+"："+summary)
		} else {
			reasons = append(reasons, "收尾回合结果为 "+string(result.Outcome))
		}
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "收尾回合没有完成分支合并")
	}
	reason := strings.Join(reasons, "；")
	_ = s.recordTaskError(ctx, store, current, reason)
	if !isTerminalStatus(current.Status) {
		_, _ = s.setTaskStatus(ctx, rootID, task.ID, StatusWaitingUser, "finish_turn_failed", reason, false)
	} else {
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: task.ID, Type: "finish_turn_failed",
			Payload:   eventPayload(map[string]any{"message": reason}),
			CreatedAt: time.Now().UTC(),
		})
	}
	if autoFinishFromContext(ctx) {
		s.recordAutoFinishFailureEvent(ctx, rootID, task.ID, "自动收尾回合失败："+reason)
	}
	release()
}

func workflowNodeResultSummary(result WorkflowNodeResult) string {
	for _, key := range []string{"summary", "message", "text", "result", "output"} {
		if v, ok := result.Output[key].(string); ok && strings.TrimSpace(v) != "" {
			return firstLine(v)
		}
	}
	return ""
}

// firstLine 取回复的第一行，用作错误摘要。
func firstLine(text string) string {
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if len(line) > 200 {
				line = line[:200] + "…"
			}
			return line
		}
	}
	return "(空回复)"
}

// acquireTaskFinish 取得某个任务的收尾权。同一任务同一时刻只允许一个收尾流程。
func (s *Service) acquireTaskFinish(rootID, taskID string) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	key := strings.TrimSpace(rootID) + "\x00" + strings.TrimSpace(taskID)
	s.mu.Lock()
	if s.taskFinish == nil {
		s.taskFinish = map[string]*finishToken{}
	}
	if _, busy := s.taskFinish[key]; busy {
		s.mu.Unlock()
		return nil, ErrTaskFinishing
	}
	s.taskFinish[key] = &finishToken{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.taskFinish, key)
		s.mu.Unlock()
	}, nil
}

// Finishing 报任务此刻是否在收尾流程里（供 UI 与服务端分流）。
func (s *Service) Finishing(rootID, taskID string) bool {
	if s == nil {
		return false
	}
	key := strings.TrimSpace(rootID) + "\x00" + strings.TrimSpace(taskID)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, busy := s.taskFinish[key]
	return busy
}

// SetFinishTurnDone 挂上「收尾回合成功之后」的回调。装配期调一次。
func (s *Service) SetFinishTurnDone(fn func(rootID, taskID string, succeeded bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.finishTurnDone = fn
	s.mu.Unlock()
}

// SetWorktreeSessionsMover 挂上「worktree 拆掉之后把相关会话搬回主 checkout」的回调。
//
// 与 SetFinishTurnDone 分开：这个由清场本身在**每条成功路径**上调用（直接收尾接口、
// 自动收尾、Router 收尾、回合收尾），不是回合结束才发生。
func (s *Service) SetWorktreeSessionsMover(fn func(ctx context.Context, rootID, taskID, worktreePath string) (int, []string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.worktreeSessionsMover = fn
	s.mu.Unlock()
}
