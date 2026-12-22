package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrCommentTargetNotActive：留言显式选择的目标不是当前 run 的活动 Agent
	// RunflowNode。拒绝，不降级到别的节点 —— 选错目标时静默改投比报错危险。
	ErrCommentTargetNotActive = errors.New("comment target is not an active agent node run")
	// ErrCommentBindingConflict：同一条留言的重试携带了与已持久化绑定不同的目标。
	// 绑定不可变，冲突必须显式返回。
	ErrCommentBindingConflict = errors.New("comment already bound to a different node run")
)

// workflowCommentBinding 是一次留言绑定判定的结果。
//
// RunflowNodeID 为空有两种完全不同的含义，用 Status 区分：
//   - pending_phase：到达时没有任何活动 Agent RunflowNode，留言开启新阶段；
//   - queued：有活动节点但还不能唯一确定（多个分支），等收束。
//
// 两者都不能在之后的节点启动时被自动改投。
type workflowCommentBinding struct {
	RunID         string
	RunflowNodeID string
	SessionKey    string
	Status        string
}

// workflowCommentRow 是投递队列要读的一行：留言正文在 task_activities 上，
// 绑定与状态在 message_queue 上（旧 continue_requests / outbox_items 已退役）。
type workflowCommentRow struct {
	DeliveryID    string
	RequestID     string
	CommentID     string
	Status        string
	RunflowNodeID string
	SessionKey    string
	Body          string
	CreatedAt     time.Time
}

// decideCommentBinding applies D3 to one comment.
//
// Precedence:
//  1. an explicit target must be an active agent node of the current run;
//     1b. an explicit target may instead be an Agent node currently waiting_user:
//     the comment is a user answer and is bound queued so the service can open
//     the next attempt with it. HumanGate/other kinds stay non-actionable.
//  2. exactly one active node and it has a session → bind immediately;
//  3. several active nodes → queued until branches converge;
//  4. no active node → pending_phase (a new execution phase, never auto-bound
//     to a node that starts later).
func decideCommentBinding(runID string, active []RunflowNode, expected string) (workflowCommentBinding, error) {
	b := workflowCommentBinding{RunID: runID}
	expected = strings.TrimSpace(expected)
	if expected != "" {
		target, ok := containsRunflowNode(active, expected)
		if !ok || strings.TrimSpace(target.SessionKey) == "" {
			return b, ErrCommentTargetNotActive
		}
		b.RunflowNodeID = target.ID
		b.SessionKey = target.SessionKey
		b.Status = ContinueRequestQueued
		return b, nil
	}
	switch len(active) {
	case 0:
		b.Status = ContinueRequestPendingPhase
	case 1:
		if strings.TrimSpace(active[0].SessionKey) == "" {
			// 正在建立会话：不允许把留言绑到空 session，也不把它误判成
			// 「没有活动节点」。等这个节点结束时的收敛检查处理。
			b.Status = ContinueRequestQueued
			return b, nil
		}
		b.RunflowNodeID = active[0].ID
		b.SessionKey = active[0].SessionKey
		b.Status = ContinueRequestQueued
	default:
		b.Status = ContinueRequestQueued
	}
	return b, nil
}

// waitingCommentTargetTx resolves an explicit comment target to the Agent
// RunflowNode that is really waiting for a user answer in this run. Historical
// waiting rows are evidence only: the run projection must still point at pending
// for the same node/candidate, mirroring the router answer tool.
func waitingCommentTargetTx(ctx context.Context, tx *sql.Tx, runID, expected string) (RunflowNode, bool, error) {
	runID = strings.TrimSpace(runID)
	expected = strings.TrimSpace(expected)
	if runID == "" || expected == "" {
		return RunflowNode{}, false, nil
	}
	var graphJSON, statesJSON string
	if err := tx.QueryRowContext(ctx, `SELECT graph_json, `+nodeStatusColumn+` FROM runflows WHERE id=?`, runID).Scan(&graphJSON, &statesJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunflowNode{}, false, nil
		}
		return RunflowNode{}, false, err
	}
	graph, err := unmarshalWorkflowJSON[WorkflowDefinition](graphJSON)
	if err != nil {
		return RunflowNode{}, false, err
	}
	states, err := unmarshalWorkflowJSON[map[string]string](statesJSON)
	if err != nil {
		return RunflowNode{}, false, err
	}
	var n RunflowNode
	if err := tx.QueryRowContext(ctx,
		`SELECT id,run_id,node_id,loop_path,iteration,session_key,status,pending_reason FROM runflow_nodes WHERE id=? AND run_id=?`,
		expected, runID).Scan(&n.ID, &n.RunID, &n.NodeID, &n.LoopPath, &n.Iteration, &n.SessionKey, &n.Status, &n.PendingReason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunflowNode{}, false, nil
		}
		return RunflowNode{}, false, err
	}
	if n.Status != RunflowNodePending || !workflowNodeAwaitingUser(n.PendingReason) || n.LoopPath != "" || states[n.NodeID] != RunflowNodePending {
		return RunflowNode{}, false, nil
	}
	node, ok := workflowNodeByID(graph, n.NodeID)
	if !ok || node.Kind != NodeKindAgent {
		return RunflowNode{}, false, nil
	}
	return n, true, nil
}

// updateCommentBindingTx 把留言改绑到 b。绑定事实落在 message_queue 行上；
// task_activities 只补 run/node 关联供审计回查。
func (s *TaskStore) updateCommentBindingTx(ctx context.Context, tx *sql.Tx, taskID, commentID string, b workflowCommentBinding) error {
	return s.setCommentBindingTx(ctx, tx, taskID, commentID, b)
}

// bindCommentInTx 在留言已经入队之后给它定目标。已绑定的留言不改绑；显式目标
// 指向别的 attempt 时判冲突。目标可以是 waiting_user 节点（用户正等这条留言）。
func (s *TaskStore) bindCommentInTx(ctx context.Context, tx *sql.Tx, taskID, commentID, expected string) (workflowCommentBinding, error) {
	msg, err := s.getCommentMessageTx(ctx, tx, taskID, commentID)
	if err != nil {
		return workflowCommentBinding{}, err
	}
	// blocked 是用户裁定过的终局：重绑不能把它复活成 pending_phase。
	if current := commentBindingFromMessage(taskID, msg); current.Status == ContinueRequestBlocked {
		if e := strings.TrimSpace(expected); e != "" {
			return workflowCommentBinding{}, ErrCommentBindingConflict
		}
		return current, nil
	}
	runID, err := runflowIDForTaskTx(ctx, tx, taskID)
	if err != nil {
		return workflowCommentBinding{}, err
	}
	current := commentBindingFromMessage(taskID, msg)
	current.RunID = runID
	if msg.NodeID != "" {
		// msg.NodeID 是图节点 id，expected 是一次 attempt 的 runflow_nodes.id。
		bound := commentQueueRunflowNodeIDTx(ctx, tx, msg)
		current.RunflowNodeID = bound
		if e := strings.TrimSpace(expected); e != "" && e != bound {
			return workflowCommentBinding{}, ErrCommentBindingConflict
		}
		return current, nil
	}
	if runID == "" {
		// 没有 workflow 运行：留言留在队列里等运行出现，不改绑。
		return current, nil
	}
	active, err := activeWorkflowAgentNodesTx(ctx, tx, runID)
	if err != nil {
		return workflowCommentBinding{}, err
	}
	b, err := decideCommentBinding(runID, active, expected)
	if errors.Is(err, ErrCommentTargetNotActive) && strings.TrimSpace(expected) != "" {
		target, ok, terr := waitingCommentTargetTx(ctx, tx, runID, expected)
		if terr != nil {
			return workflowCommentBinding{}, terr
		}
		if ok {
			b = workflowCommentBinding{RunID: runID, RunflowNodeID: target.ID, SessionKey: target.SessionKey, Status: ContinueRequestQueued}
			err = nil
		}
	}
	if err != nil {
		return workflowCommentBinding{}, err
	}
	if err := s.updateCommentBindingTx(ctx, tx, taskID, commentID, b); err != nil {
		return workflowCommentBinding{}, err
	}
	return b, nil
}

// BindCommentToActiveRunflowNode re-evaluates an existing unbound comment against
// the current active Agent RunflowNodes. It is the explicit-target entry point and
// the convergence path used after a node finishes. A bound comment never moves.
func (s *TaskStore) BindCommentToActiveRunflowNode(ctx context.Context, taskID, commentID, expectedRunflowNodeID string) (ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	commentID = strings.TrimSpace(commentID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ContinueRequest{}, err
	}
	defer tx.Rollback()
	body, err := commentActivityBody(ctx, tx, taskID, commentID)
	if err != nil {
		return ContinueRequest{}, err
	}
	msg, err := s.ensureCommentQueueRow(ctx, tx, taskID, commentID, body)
	if err != nil {
		return ContinueRequest{}, err
	}
	if msg.NodeID != "" && strings.TrimSpace(expectedRunflowNodeID) != "" && expectedRunflowNodeID != msg.NodeID {
		return ContinueRequest{}, ErrCommentBindingConflict
	}
	b, berr := s.bindCommentInTx(ctx, tx, taskID, commentID, expectedRunflowNodeID)
	if berr != nil {
		return ContinueRequest{}, berr
	}
	if err := tx.Commit(); err != nil {
		return ContinueRequest{}, err
	}
	return ContinueRequest{
		RequestID: commentID, TaskID: taskID, CommentID: commentID, Status: b.Status,
		RunflowNodeID: b.RunflowNodeID, SessionKey: b.SessionKey,
		CreatedAt: msg.CreatedAt, UpdatedAt: msg.CreatedAt,
	}, nil
}

// DeliverActivityToActiveNodes 把一条用户留言投给显式节点集合（nodeIDs）或当前
// 全部活动 Agent 节点（broadcast）。单目标沿用源留言的绑定；多目标时为每个目标
// 生成一条隐藏副本 —— 一条队列行只能绑一个目标，绑两次会被判冲突。所有校验与
// 写入在同一事务里：任一目标不合法则整体不写。
//
// 兼容旧路径（deliver 动作入口已退役，生产无调用方，仅测试钉住扇出语义）：
// 正文经 task_activities 行中转；新运行时用 DeliverRouterMessageToNodeSession。
func (s *TaskStore) DeliverActivityToActiveNodes(ctx context.Context, taskID, activityID string, nodeIDs []string, broadcast bool) ([]ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	activityID = strings.TrimSpace(activityID)
	if taskID == "" || activityID == "" {
		return nil, errors.New("task id and activity id required")
	}
	if broadcast && len(nodeIDs) > 0 {
		return nil, errors.New("deliver target and broadcast are mutually exclusive")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var body, author, taskStatus, actType, role, choice, version string
	if err := tx.QueryRowContext(ctx,
		`SELECT a.body, a.author, a.type, a.role, a.workflow_choice, a.workflow_version_id, t.status
		 FROM task_activities a JOIN tasks t ON t.id=a.task_id
		 WHERE a.task_id=? AND a.id=?`, taskID, activityID).
		Scan(&body, &author, &actType, &role, &choice, &version, &taskStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrActivityNotFound
		}
		return nil, err
	}
	if err := routeTaskStatusError(taskStatus); err != nil {
		return nil, err
	}
	if strings.TrimSpace(author) == "" {
		author = "user"
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	// 留言在 node 通道里只有一行；重复投递不产生第二份。
	if _, err := s.ensureCommentQueueRow(ctx, tx, taskID, activityID, body); err != nil {
		return nil, err
	}

	runID, err := runflowIDForTaskTx(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	active, err := activeWorkflowAgentNodesTx(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	targets, err := resolveDeliveryTargets(active, nodeIDs, broadcast)
	if err != nil {
		return nil, err
	}

	if len(targets) == 1 {
		b, err := s.bindCommentInTx(ctx, tx, taskID, activityID, targets[0].ID)
		if err != nil {
			return nil, err
		}
		if b.Status != ContinueRequestQueued || b.RunflowNodeID == "" {
			return nil, errors.New("no active agent node run to deliver to")
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return []ContinueRequest{continueRequestFromBinding(taskID, activityID, b, s.now().UTC())}, nil
	}

	reqs := make([]ContinueRequest, 0, len(targets))
	for _, target := range targets {
		copyID := activityID + "@fanout@" + target.ID
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO task_activities
			 (id, task_id, type, author, role, body, workflow_choice, workflow_version_id, hidden, created_at, updated_at)
			 VALUES (?,?,?,?,?,?,?,?,1,?,?)`,
			copyID, taskID, actType, author, role, body, choice, version, now, now); err != nil {
			return nil, err
		}
		// 每个目标一条独立的 node 通道队列行；幂等键带上目标，重放不会多投。
		if _, err := s.ensureCommentQueueRow(ctx, tx, taskID, copyID, body); err != nil {
			return nil, err
		}
		queue := s.MessageQueueTx(tx)
		// 队列行存图节点 id（投递目标按它匹配），target.ID 是一次 attempt。
		graphNodeID := runflowGraphNodeIDTx(ctx, tx, target.ID)
		if graphNodeID == "" {
			return nil, fmt.Errorf("workflow node %q has no graph node id", target.ID)
		}
		if _, err := queue.RetargetMessage(ctx, commentQueueID(copyID), runID, graphNodeID, target.ID, target.SessionKey,
			runflowNodeBindingVersionTx(ctx, tx, target.ID), MessageStateQueued); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET run_id=?, node_run_id=? WHERE task_id=? AND id=?`,
			runID, target.ID, taskID, copyID); err != nil {
			return nil, err
		}
		reqs = append(reqs, ContinueRequest{
			RequestID: copyID, TaskID: taskID, CommentID: copyID,
			Status: ContinueRequestQueued, RunflowNodeID: target.ID, SessionKey: target.SessionKey,
			CreatedAt: s.now().UTC(), UpdatedAt: s.now().UTC(),
		})
	}

	// 源留言本身不再等待投递：内容已经通过副本送达全部目标。
	if err := discardCommentMessage(ctx, s, tx, taskID, activityID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return reqs, nil
}

// DeliverActivityToActiveRunflowNode 把一条已落库的用户留言作为「运行中补充消息」
// 交给当前唯一的活动 Agent RunflowNode。留言在同一事务里绑定到
// message_queue，绑定按 D3 冻结；回复会出现在节点会话里，而不是任务对话流里的
// 占位回复上。原 route 模式的 deliver_to_active_run 入口已随计划 24 章删除，
// 此方法暂留作后续批次的隔离设施。
func (s *TaskStore) DeliverActivityToActiveRunflowNode(ctx context.Context, taskID, activityID, expectedRunflowNodeID string) (ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	activityID = strings.TrimSpace(activityID)
	if taskID == "" || activityID == "" {
		return ContinueRequest{}, errors.New("task id and activity id required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ContinueRequest{}, err
	}
	defer tx.Rollback()
	// Read task status in the transaction that creates the binding. A pause that
	// committed first must block delivery even while the Agent node remains running.
	var body, author, taskStatus string
	if err := tx.QueryRowContext(ctx,
		`SELECT a.body, a.author, t.status FROM task_activities a JOIN tasks t ON t.id=a.task_id
		 WHERE a.task_id=? AND a.id=?`, taskID, activityID).Scan(&body, &author, &taskStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContinueRequest{}, ErrActivityNotFound
		}
		return ContinueRequest{}, err
	}
	if err := routeTaskStatusError(taskStatus); err != nil {
		return ContinueRequest{}, err
	}
	if strings.TrimSpace(author) == "" {
		author = "user"
	}
	if _, err := s.ensureCommentQueueRow(ctx, tx, taskID, activityID, body); err != nil {
		return ContinueRequest{}, err
	}
	b, err := s.bindCommentInTx(ctx, tx, taskID, activityID, expectedRunflowNodeID)
	if err != nil {
		return ContinueRequest{}, err
	}
	if b.Status != ContinueRequestQueued || b.RunflowNodeID == "" {
		return ContinueRequest{}, errors.New("no single active agent node run to deliver to")
	}
	if err := tx.Commit(); err != nil {
		return ContinueRequest{}, err
	}
	return ContinueRequest{
		RequestID: activityID, TaskID: taskID, CommentID: activityID,
		Status: b.Status, RunflowNodeID: b.RunflowNodeID, SessionKey: b.SessionKey,
		CreatedAt: s.now().UTC(), UpdatedAt: s.now().UTC(),
	}, nil
}
