package kanban

import (
	"context"
	"strings"
	"time"
)

// 收尾回合的执行载体（Task 9）：BeginFinishWorktree 不再走 directExecutor，而是把
// 收尾落成一个内置单节点 Runflow，节点经 WorkflowNodeRunner 执行、RunflowNode 落库可
// 审计；「跑完没有」的判定挪到结算钩子 maybeCompleteFinishTurn —— driver 只在真实
// 终态时结算，这里不轮询、不猜。

// finishTurnState 登记一个收尾 Runflow。收尾权（release）一直攥到结算那一刻才还
// 回去：收尾进行中新来的留言/收尾会被 ErrTaskFinishing 挡住。
type finishTurnState struct {
	rootID  string
	task    Task
	auto    bool
	release func()
}

func (s *Service) registerFinishTurn(runID string, st *finishTurnState) {
	s.mu.Lock()
	if s.finishRuns == nil {
		s.finishRuns = make(map[string]*finishTurnState)
	}
	s.finishRuns[runID] = st
	s.mu.Unlock()
}

// takeFinishTurn 取出并删除登记：结算可能对同一个 Run 跑不止一次（批准后续跑、
// 启动补账），收尾语义只该执行第一趟。
func (s *Service) takeFinishTurn(runID string) *finishTurnState {
	s.mu.Lock()
	st := s.finishRuns[runID]
	delete(s.finishRuns, runID)
	s.mu.Unlock()
	return st
}

// beginFinishRun 把收尾回合落成一个内置单节点 Runflow 并唤醒 driver。失败兜底
// 与旧的同步路径同语义：任务放回 waiting_user、记 finish_turn_failed，自动收尾
// 另记失败事件（否则 finish_auto_queued 会永久挡住后续重试）。
func (s *Service) beginFinishRun(ctx context.Context, store *TaskStore, task Task, release func(), auto bool) {
	activities := NewActivityStore(store.db)
	failSetup := func(reason string) {
		_ = s.recordTaskError(ctx, store, task, reason)
		if !isTerminalStatus(task.Status) {
			_, _ = s.setTaskStatus(ctx, task.RootID, task.ID, StatusWaitingUser, "finish_turn_failed", reason, false)
		}
		if auto && reason != "" {
			s.recordAutoFinishFailureEvent(ctx, task.RootID, task.ID, "自动收尾回合失败："+reason)
		}
		release()
	}

	agentAct := &TaskActivity{
		ID: newID("act"), TaskID: task.ID, RootID: task.RootID,
		Type: ActivityTypeAgentReply, Role: RoleAgent, Body: "",
		Status: ActivityStatusRunning, WorkflowChoice: CommentWorkflowChoiceDisabled,
	}
	if err := activities.Insert(ctx, agentAct); err != nil {
		failSetup(err.Error())
		return
	}

	graph := builtinWorkflowGraph(TurnSelection{}, finishTurnPromptTemplate)
	run := &Runflow{
		ID:          newRunID(),
		TaskID:      task.ID,
		WorkflowID:  WorkflowBuiltInID,
		Revision:    1,
		Graph:       graph,
		TriggeredBy: WorkflowTriggeredByUser,
		NodeStates:  map[string]string{},
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
		ActivityID:  agentAct.ID,
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		failActivitySetup(activities, agentAct.ID, err)
		failSetup(err.Error())
		return
	}
	if err := activities.SetWorkflowLink(ctx, agentAct.ID, run.ID, ""); err != nil {
		failActivitySetup(activities, agentAct.ID, err)
		failSetup(err.Error())
		return
	}
	s.broadcastWorkflowActivity(ctx, store, agentAct, true, nil)

	s.registerFinishTurn(run.ID, &finishTurnState{rootID: task.RootID, task: task, auto: auto, release: release})
	if err := s.WakeRunflow(ctx, task.RootID, task.ID, "worktree_finish"); err != nil {
		// 唤醒失败：Runflow 停在原地，结算钩子不会来 —— 按收尾失败落账，别把令牌
		// 攥到天荒地老。
		s.takeFinishTurn(run.ID)
		failSetup(err.Error())
	}
}

func failActivitySetup(activities *ActivityStore, activityID string, err error) {
	text := err.Error()
	_ = activities.UpdateStatus(context.Background(), activityID, ActivityStatusFailed, &text)
}

// maybeCompleteFinishTurn 在收尾 Runflow 结算时执行收尾语义：节点产出带完成标记
// 才算收尾成功，触发清场回调（或未装配回调时落账）；否则任务放回 waiting_user 并
// 记 finish_turn_failed —— 这条失败事件是 ResumeBlockedWorktreeFinish 的续跑判据。
func (s *Service) maybeCompleteFinishTurn(ctx context.Context, store *TaskStore, run *Runflow, status string) {
	st := s.takeFinishTurn(run.ID)
	if st == nil {
		return
	}
	succeeded, text := finishRunResult(ctx, store, run)
	if succeeded {
		s.mu.Lock()
		fn := s.finishTurnDone
		s.mu.Unlock()
		// 先把收尾权还回去再起 goroutine：清场入口自己会 acquireTaskFinish，令牌
		// 还攥在这里时 goroutine 若先被调度到，会拿到 ErrTaskFinishing。
		st.release()
		if fn == nil {
			// 未装配清场回调（单测、老装配）：至少把任务从 running 收口。
			s.RecordFinishOutcome(ctx, st.rootID, st.task.ID, true, "")
			return
		}
		go fn(st.rootID, st.task.ID, true)
		return
	}

	autoReason := ""
	if status != ActivityStatusCompleted {
		autoReason = strings.TrimSpace(workflowReplyReason(ctx, store, run))
		if autoReason == "" {
			autoReason = "收尾回合没有跑完"
		}
	} else {
		autoReason = "收尾回合没有回报完成标记，需要你确认：" + firstLine(text)
	}
	task := st.task
	if cur, err := store.GetTask(ctx, st.task.ID); err == nil {
		task = cur
	}
	_ = s.recordTaskError(ctx, store, task, autoReason)
	if !isTerminalStatus(task.Status) {
		_, _ = s.setTaskStatus(ctx, st.rootID, st.task.ID, StatusWaitingUser, "finish_turn_failed", autoReason, false)
	}
	if st.auto && autoReason != "" {
		s.recordAutoFinishFailureEvent(ctx, st.rootID, st.task.ID, "自动收尾回合失败："+autoReason)
	}
	st.release()
}

// finishRunResult 读收尾 Runflow 的节点产出：完成标记定成败，正文给失败原因。
func finishRunResult(ctx context.Context, store *TaskStore, run *Runflow) (bool, string) {
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return false, ""
	}
	text := ""
	for i := range runflowNodes {
		if runflowNodes[i].Status != RunflowNodeSuccess {
			continue
		}
		text = runflowNodeText(runflowNodes[i], "summary", "message", "text", "result", "output")
		for _, value := range runflowNodes[i].Output {
			if v, ok := value.(string); ok && strings.Contains(v, finishTurnDoneMarker) {
				return true, text
			}
		}
	}
	return false, text
}
