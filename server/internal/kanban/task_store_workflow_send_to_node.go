package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DeliverActivityToRunflowNode 把一条已落库的留言绑定到指定的 Agent RunflowNode，**不要求
// 它是活动节点**。send_to_node 用它。
//
// 与 DeliverActivityToActiveRunflowNode / DeliverActivityToActiveNodes 的分工：那两条
// 的目标集合是「本轮正在跑的 Agent 节点」，绑定由 decideCommentBinding 推导。这里
// 目标由调用方点名，绑定不再经过活动集合 —— 于是 Router 可以把话送进一条 brief
// 没列进 current_nodes 的 lane（并行执行里 current_nodes 只收 status=running 的行）。
//
// 可绑定 running（必须有会话）、pending、queued（会话可为空，待首次启动后
// 消费）。fail/unknown 的重试由应用层先建新尝试再绑定；success/cancelled/
// waiting_user 需要先重新打开、恢复或答复，不能靠把话塞进旧会话假装送达。
func (s *TaskStore) DeliverActivityToRunflowNode(ctx context.Context, taskID, activityID, runflowNodeID string) (ContinueRequest, error) {
	return s.DeliverActivityToRunflowNodeSession(ctx, taskID, activityID, runflowNodeID, "")
}

// DeliverRouterMessageToNodeSession 把 Router 的一条指令作为节点留言投递：正文与
// 作者随参数走（G-WTQ 退役：不再经 task_activities 占位行，留言真值是
// message_queue 的一行）。绑定与校验语义与旧路径一致。
func (s *TaskStore) DeliverRouterMessageToNodeSession(ctx context.Context, taskID, messageID, body, runflowNodeID, requestedSessionKey string) (ContinueRequest, error) {
	return s.deliverMessageToNodeSession(ctx, taskID, messageID, body, "router", runflowNodeID, requestedSessionKey, nil)
}

// DeliverActivityToRunflowNodeSession optionally targets an earlier session of the same
// workflow node. The requested session must be persisted on one of that node's rows;
// replay keeps the original binding instead of moving the message.
//
// 旧数据兼容路径：正文/作者从 task_activities 行回读，只服务旧留言回放与测试；
// 新运行时用 DeliverRouterMessageToNodeSession（正文随参数走）。
func (s *TaskStore) DeliverActivityToRunflowNodeSession(ctx context.Context, taskID, activityID, runflowNodeID, requestedSessionKey string) (ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	activityID = strings.TrimSpace(activityID)
	if taskID == "" || activityID == "" {
		return ContinueRequest{}, errors.New("task id and activity id required")
	}
	var body, author string
	if err := s.db.QueryRowContext(ctx,
		`SELECT body, author FROM task_activities WHERE task_id=? AND id=?`, taskID, activityID).Scan(&body, &author); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContinueRequest{}, ErrActivityNotFound
		}
		return ContinueRequest{}, err
	}
	return s.deliverMessageToNodeSession(ctx, taskID, activityID, body, author, runflowNodeID, requestedSessionKey, nil)
}

func (s *TaskStore) deliverMessageToNodeSession(ctx context.Context, taskID, messageID, body, author, runflowNodeID, requestedSessionKey string, expected *RunflowNode) (ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	messageID = strings.TrimSpace(messageID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	requestedSessionKey = strings.TrimSpace(requestedSessionKey)
	if taskID == "" || messageID == "" || runflowNodeID == "" {
		return ContinueRequest{}, errors.New("task id, message id and node run id required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ContinueRequest{}, err
	}
	defer tx.Rollback()

	var taskStatus string
	if err := tx.QueryRowContext(ctx,
		`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&taskStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContinueRequest{}, fmt.Errorf("task %s not found", taskID)
		}
		return ContinueRequest{}, err
	}
	if err := routeTaskStatusError(taskStatus); err != nil {
		return ContinueRequest{}, err
	}
	if strings.TrimSpace(author) == "" {
		author = "router"
	}
	// 留言行本身可能还不存在（Router 自己写的话没有来源留言）。先补齐，绑定才有锚点。
	msg, err := s.ensureCommentQueueRow(ctx, tx, taskID, messageID, body)
	if err != nil {
		return ContinueRequest{}, err
	}

	// 绑定过的留言不再移动 —— 重放同一条动作不能把话改投到别的节点。
	if strings.TrimSpace(msg.NodeID) != "" {
		if msg.NodeID != runflowNodeID || (requestedSessionKey != "" && msg.TargetSessionKey != requestedSessionKey) {
			return ContinueRequest{}, ErrCommentBindingConflict
		}
		return ContinueRequest{
			RequestID: messageID, TaskID: taskID, CommentID: messageID,
			Status: commentStatusFromState(msg.State), RunflowNodeID: msg.NodeID, SessionKey: msg.TargetSessionKey,
			CreatedAt: msg.CreatedAt, UpdatedAt: msg.CreatedAt,
		}, nil
	}

	var n RunflowNode
	if err := tx.QueryRowContext(ctx,
		`SELECT id, run_id, node_id, status, pending_reason, session_key, binding_version, execution_gen FROM runflow_nodes WHERE id=?`,
		runflowNodeID).Scan(&n.ID, &n.RunID, &n.NodeID, &n.Status, &n.PendingReason, &n.SessionKey, &n.BindingVersion, &n.ExecutionGen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContinueRequest{}, fmt.Errorf("%w: node run %s not found", ErrCommentTargetNotActive, runflowNodeID)
		}
		return ContinueRequest{}, err
	}
	runID, err := runflowIDForTaskTx(ctx, tx, taskID)
	if err != nil {
		return ContinueRequest{}, err
	}
	if n.RunID != runID {
		return ContinueRequest{}, fmt.Errorf("%w: node run %s is not in the task's current run", ErrCommentTargetNotActive, runflowNodeID)
	}
	if expected != nil && !sameRunningExecution(*expected, n) {
		return ContinueRequest{}, ErrProjectActionSubmitConflict
	}
	switch n.Status {
	case RunflowNodeRunning:
		if strings.TrimSpace(n.SessionKey) == "" {
			return ContinueRequest{}, fmt.Errorf("%w: node %s is running but has no session yet", ErrCommentTargetNotActive, n.NodeID)
		}
	case RunflowNodePending:
		// 等答复/审批与 recovery-parked 的行各有收口方（answer_ask / resume_node），
		// 直接投递会把话塞进没人消费的队列 —— 与旧 waiting_user/unknown 同口径拒绝。
		if workflowNodeAwaitingUser(n.PendingReason) || n.PendingReason == RunflowNodePendingReasonRecoveryRequired {
			return ContinueRequest{}, fmt.Errorf("%w: node %s is pending (%s); settle it before sending", ErrCommentTargetNotActive, n.NodeID, n.PendingReason)
		}
		// 尚无会话的待运行节点也能持久排队：绑定保留在命名的尝试上，等它
		// 真正启动并拿到会话后再由正常投递路径消费。
	default:
		return ContinueRequest{}, fmt.Errorf("%w: node %s is %s; send_to_node cannot deliver to this status", ErrCommentTargetNotActive, n.NodeID, n.Status)
	}
	targetSessionKey := n.SessionKey
	if requestedSessionKey != "" {
		var sessionAttempts int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM runflow_nodes WHERE run_id=? AND node_id=? AND session_key=?`,
			runID, n.NodeID, requestedSessionKey).Scan(&sessionAttempts); err != nil {
			return ContinueRequest{}, err
		}
		if sessionAttempts == 0 {
			return ContinueRequest{}, fmt.Errorf("%w: session %s is not bound to node %s", ErrCommentTargetNotActive, requestedSessionKey, n.NodeID)
		}
		targetSessionKey = requestedSessionKey
	}

	// 队列行已经存在（上面 ensure 补齐的），这里只改绑，不再入队。
	b := workflowCommentBinding{RunID: runID, RunflowNodeID: n.ID, SessionKey: targetSessionKey, Status: ContinueRequestQueued}
	if err := s.updateCommentBindingTx(ctx, tx, taskID, messageID, b); err != nil {
		return ContinueRequest{}, err
	}
	if expected != nil && ctx.Value(projectCorrectionFactKey{}) != nil {
		run, err := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, n.RunID))
		if err != nil {
			return ContinueRequest{}, err
		}
		if err := guardProjectRepairFactTx(context.WithValue(ctx, projectCorrectionOperationKey{}, "send"), tx, run, n, time.Now().UTC()); err != nil {
			return ContinueRequest{}, err
		}
	}
	if expected != nil {
		if err := projectCorrectionReceipt(ctx, tx, n, msg.ID, correctionQueued); err != nil {
			return ContinueRequest{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ContinueRequest{}, err
	}
	return ContinueRequest{
		RequestID: messageID, TaskID: taskID, CommentID: messageID,
		Status: b.Status, RunflowNodeID: n.ID, SessionKey: targetSessionKey,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}, nil
}
