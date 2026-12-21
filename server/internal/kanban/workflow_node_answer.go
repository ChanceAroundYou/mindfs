package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrWorkflowNodeAnswerNotActionable 表示目标节点当前不接受「用户答复」：
// 它不在 waiting_user、不是 Agent 节点，或者这一轮根本不该由答复来推进。
var ErrWorkflowNodeAnswerNotActionable = errors.New("workflow node is not waiting for an answer")

// AnswerWaitingWorkflowNode 把一个停在 waiting_user 的 Agent 节点重开一次尝试，
// 并把用户答复一起带进去。created 表示这次调用是否真的建了新尝试：同一答复活动
// 的重放返回既有行且 created=false，回执据此区分「已重跑」与「此前已交过」。
//
// 为什么不是 deliver：投递只在节点回合**结束**时被消费，停住的节点没有在跑的
// 回合，留言永远等不到投递（2026-11-19 task_2ea72d70e560f8e3）。
// 为什么不是普通 retry：retry 不带消息，用户答了也没人看。
func (s *Service) AnswerWaitingWorkflowNode(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID string) (RunflowNode, bool, error) {
	return s.AnswerWaitingWorkflowNodeWithSession(ctx, rootID, taskID, runflowNodeID, body, activityID, "", "")
}

// AnswerWaitingWorkflowNodeWithSession is the explicit Router path. continue keeps
// the current binding unless sessionKey selects another attempt of the same node;
// new deliberately creates a fresh session for the answered attempt.
func (s *Service) AnswerWaitingWorkflowNodeWithSession(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID, sessionMode, sessionKey string) (RunflowNode, bool, error) {
	if s == nil {
		return RunflowNode{}, false, errors.New("kanban service not configured")
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return RunflowNode{}, false, errors.New("user answer required")
	}
	activityID = strings.TrimSpace(activityID)
	store, task, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if task.Status == StatusPaused {
		return RunflowNode{}, false, ErrTaskPaused
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if !found {
		return RunflowNode{}, false, fmt.Errorf("%w: task has no workflow run", ErrWorkflowNodeAnswerNotActionable)
	}
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, false, err
	}
	// 重放只能返回原答复的逻辑节点，不能把另一节点的请求误报为已处理。
	if activityID != "" {
		prior, err := answeredNodeID(ctx, store.db, run.ID, activityID)
		if err != nil {
			return RunflowNode{}, false, err
		}
		target := strings.TrimSpace(runflowNodeID)
		for _, nr := range runs {
			got, _ := nr.Input["user_answer_activity_id"].(string)
			if prior != nr.ID && (prior != "" || strings.TrimSpace(got) != activityID) {
				continue
			}
			if target != "" && target != nr.ID {
				requested, err := store.RunflowNodeByID(ctx, target)
				if err != nil {
					return RunflowNode{}, false, err
				}
				if requested.RunID != run.ID || requested.NodeID != nr.NodeID || requested.LoopPath != nr.LoopPath || requested.Iteration != nr.Iteration {
					return RunflowNode{}, false, ErrWorkflowNodeAnswerNotActionable
				}
			}
			return nr, false, nil
		}
	}
	original, err := s.answerTargetRunflowNode(ctx, store, run, runflowNodeID, runs)
	if err != nil {
		return RunflowNode{}, false, err
	}
	sessionMode = strings.TrimSpace(sessionMode)
	if sessionMode == "" {
		if strings.TrimSpace(original.SessionKey) == "" {
			sessionMode = RouterSessionModeNew
		} else {
			sessionMode = RouterSessionModeContinue
		}
	}
	if sessionMode != RouterSessionModeNew && sessionMode != RouterSessionModeContinue {
		return RunflowNode{}, false, fmt.Errorf("%w: invalid session mode %q", ErrWorkflowNodeAnswerNotActionable, sessionMode)
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey != "" && sessionMode != RouterSessionModeContinue {
		return RunflowNode{}, false, fmt.Errorf("%w: session_key requires session_mode=continue", ErrWorkflowNodeAnswerNotActionable)
	}
	targetSessionKey := ""
	if sessionMode == RouterSessionModeContinue {
		targetSessionKey = sessionKey
		if targetSessionKey == "" {
			targetSessionKey = strings.TrimSpace(original.SessionKey)
		}
		if targetSessionKey == "" {
			return RunflowNode{}, false, fmt.Errorf("%w: node %s has no session to continue", ErrWorkflowNodeAnswerNotActionable, original.NodeID)
		}
		belongs, err := store.WorkflowNodeHasSession(ctx, run.ID, original.NodeID, targetSessionKey)
		if err != nil {
			return RunflowNode{}, false, err
		}
		if !belongs {
			return RunflowNode{}, false, fmt.Errorf("%w: session %s is not a session of node %s", ErrWorkflowNodeAnswerNotActionable, targetSessionKey, original.NodeID)
		}
	}
	for _, key := range []string{original.SessionKey, targetSessionKey} {
		if key != "" && s.sessionRunning(key) {
			return RunflowNode{}, false, fmt.Errorf("%w: session %s is still replying; use send_to_node or wait for it to settle", ErrWorkflowNodeAnswerNotActionable, key)
		}
	}
	// 别的节点在跑不再挡答复。三条并行 lane 里「一条在跑、两条等答复」是常态；
	// 全局 running>0 一律拒会让 Router 只能等所有 lane 停稳才能回话。目标节点
	// 自己的状态由 answerTargetRunflowNode 判（它只认 waiting_user 的最新尝试）。

	// G-WTL（2026-12-17）：这里原先有一段「查活跃 Worker、活着就把答复塞进
	// workflow_worker_queue 等它收尾时消费」的分支。workflow_workers 从来没人写入
	// （唯一写方是没被调用的迁移函数），GetActiveWorker 恒返回 nil，那条分支从未
	// 执行过；答复的真实路径一直是下面新建一次带答复的尝试。
	answered, created, err := store.createAnsweredRunflowNodeWithSessionMode(ctx, run, original, body, activityID, sessionMode, targetSessionKey)
	if err != nil {
		return RunflowNode{}, false, err
	}
	if !created {
		if activityID != "" {
			return answered, false, nil
		}
		return RunflowNode{}, false, ErrWorkflowNodeAnswerNotActionable
	}
	reason := "user_answer"
	if isRouterNodeAnswer(answered.Input) {
		reason = "router_answer"
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: run.ID, Type: WorkflowEventNodeRetried, NodeID: original.NodeID, RunflowNodeID: answered.ID,
		Attempt: answered.Attempt, Payload: map[string]any{
			"execution_gen":      answered.ExecutionGen,
			"reason":             reason,
			"answer_activity_id": activityID,
			"answer_excerpt":     truncateRouterText(body, 200),
			"session_mode":       sessionMode,
			"session_key":        targetSessionKey,
		},
	}); err != nil {
		return RunflowNode{}, false, err
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		return RunflowNode{}, false, err
	}
	_ = store.AddEvent(ctx, TaskEvent{
		ID: newID("event"), TaskID: task.ID, Type: "workflow_node_answered",
		Payload: eventPayload(map[string]any{
			"graph_node_id": original.NodeID, "node_id": answered.ID,
			"execution_gen": answered.ExecutionGen, "answer_activity_id": activityID,
			"session_mode": sessionMode, "session_key": targetSessionKey,
		}),
		CreatedAt: time.Now().UTC(),
	})
	if err := s.WakeRunflow(ctx, rootID, task.ID, "answer"); err != nil {
		return RunflowNode{}, false, err
	}
	return answered, true, nil
}

// answerTargetRunflowNode 解析「这段话该回给哪个节点」：给了 ID 就只认它，没给就
// 要求恰好一个候选。多候选绝不猜 —— 猜错会把答复写进另一个节点的会话。
//
// 历史行会永久停在 waiting_user，所以候选先按节点折叠到**最新尝试**：同一节点
// 的多行等待不算多个候选，答复也永远从当前尝试派生，不能从陈旧行派生。
func (s *Service) answerTargetRunflowNode(ctx context.Context, store *TaskStore, run *Runflow, runflowNodeID string, runs []RunflowNode) (RunflowNode, error) {
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	waiting := latestAnswerableByNode(run, runs)
	if runflowNodeID != "" {
		original, err := store.RunflowNodeByID(ctx, runflowNodeID)
		if err != nil {
			return RunflowNode{}, err
		}
		if err := answerableRunflowNode(run, original, runs); err == nil {
			// 陈旧 ID 也是合法目标：该节点投影仍是 waiting_user 时，答复应当
			// 落在它当前的尝试上，而不是被拒绝或被当成重放（#152）。
			if current, ok := waiting[original.NodeID]; ok && current.Attempt > original.Attempt {
				return current, nil
			}
			return original, nil
		}
		// 显式 ID 已经不是 waiting_user 时，只有「同一节点仍有最新等待尝试」
		// 才允许向前解析；否则明确失败，绝不换个节点。
		if current, ok := waiting[original.NodeID]; ok && original.RunID == run.ID && original.LoopPath == current.LoopPath && original.Iteration == current.Iteration {
			return current, nil
		}
		return RunflowNode{}, answerableRunflowNode(run, original, runs)
	}
	switch len(waiting) {
	case 0:
		return RunflowNode{}, fmt.Errorf("%w: no agent node is waiting for an answer", ErrWorkflowNodeAnswerNotActionable)
	case 1:
		for _, nr := range waiting {
			return nr, nil
		}
	}
	ids := make([]string, 0, len(waiting))
	for _, nr := range waiting {
		ids = append(ids, nr.NodeID)
	}
	return RunflowNode{}, fmt.Errorf("%w: %d agent nodes are waiting (%s); name one explicitly", ErrWorkflowNodeAnswerNotActionable, len(waiting), strings.Join(ids, "、"))
}

// latestAnswerableByNode 把可答复的行按节点折叠成当前尝试（attempt 最大的那行）。
func latestAnswerableByNode(run *Runflow, runs []RunflowNode) map[string]RunflowNode {
	latest := make(map[string]RunflowNode)
	for _, nr := range runs {
		if answerableRunflowNode(run, nr, runs) != nil {
			continue
		}
		if prev, ok := latest[nr.NodeID]; !ok || nr.Attempt > prev.Attempt {
			latest[nr.NodeID] = nr
		}
	}
	return latest
}

func answerableRunflowNode(run *Runflow, nr RunflowNode, runs []RunflowNode) error {
	if run == nil || nr.RunID != run.ID {
		return fmt.Errorf("%w: node run does not belong to this run", ErrWorkflowNodeAnswerNotActionable)
	}
	if nr.LoopPath != "" {
		return fmt.Errorf("%w: loop-internal nodes cannot be answered directly", ErrWorkflowNodeAnswerNotActionable)
	}
	if nr.Status != RunflowNodeWaitingUser {
		return fmt.Errorf("%w: node run %s is %s", ErrWorkflowNodeAnswerNotActionable, nr.ID, nr.Status)
	}
	// 「现在停没停」看这个节点的最新一次尝试：答复与重试都建 attempt+1，所以历史
	// waiting_user 行自动失效，不必依赖投影有没有跟上（投影会落后一行，#59）。
	if latest, ok := latestRunflowNodeOf(runs, nr.NodeID); ok && latest.Status != RunflowNodeWaitingUser {
		return fmt.Errorf("%w: node %s latest attempt is %s", ErrWorkflowNodeAnswerNotActionable, nr.NodeID, latest.Status)
	}
	// 投影只剩否决票：被新留言取代的 Run 把投影冻成 cancelled 而不动行，只有它
	// 能挡住旧 Run 复活（见 markRunflowSuperseded）。
	if state := strings.TrimSpace(run.NodeStates[nr.NodeID]); state == RunflowNodeCancelled {
		return fmt.Errorf("%w: node %s belongs to a superseded run", ErrWorkflowNodeAnswerNotActionable, nr.NodeID)
	}
	node, ok := workflowNodeByID(run.Graph, nr.NodeID)
	if !ok {
		return fmt.Errorf("%w: node %s is not in this run graph", ErrWorkflowNodeAnswerNotActionable, nr.NodeID)
	}
	if node.Kind == NodeKindHumanGate {
		return fmt.Errorf("%w: HumanGate waits for approve/reject, not a free-text answer", ErrWorkflowNodeAnswerNotActionable)
	}
	if node.Kind != NodeKindAgent {
		return fmt.Errorf("%w: node %s is %s, not agent", ErrWorkflowNodeAnswerNotActionable, nr.NodeID, node.Kind)
	}
	return nil
}

const routerNodeAnswerPrefix = "router-answer:"

func isRouterNodeAnswer(input map[string]any) bool {
	id, _ := input["user_answer_activity_id"].(string)
	return strings.HasPrefix(id, routerNodeAnswerPrefix)
}
