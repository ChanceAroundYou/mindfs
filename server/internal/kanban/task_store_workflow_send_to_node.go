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

// DeliverActivityToRunflowNodeSession optionally targets an earlier session of the same
// workflow node. The requested session must be persisted on one of that node's rows;
// replay keeps the original binding instead of moving the message.
func (s *TaskStore) DeliverActivityToRunflowNodeSession(ctx context.Context, taskID, activityID, runflowNodeID, requestedSessionKey string) (ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	activityID = strings.TrimSpace(activityID)
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	requestedSessionKey = strings.TrimSpace(requestedSessionKey)
	if taskID == "" || activityID == "" || runflowNodeID == "" {
		return ContinueRequest{}, errors.New("task id, activity id and node run id required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ContinueRequest{}, err
	}
	defer tx.Rollback()

	var body, author, taskStatus, rootID string
	if err := tx.QueryRowContext(ctx,
		`SELECT a.body, a.author, t.status, t.root_id FROM task_activities a JOIN tasks t ON t.id=a.task_id
		 WHERE a.task_id=? AND a.id=?`, taskID, activityID).Scan(&body, &author, &taskStatus, &rootID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ContinueRequest{}, ErrActivityNotFound
		}
		return ContinueRequest{}, err
	}
	if err := routeTaskStatusError(taskStatus); err != nil {
		return ContinueRequest{}, err
	}
	if strings.TrimSpace(author) == "" {
		author = "router"
	}
	now := s.now().UTC().Format(time.RFC3339Nano)

	// 留言行本身可能还不存在（Router 自己写的话没有来源留言）。先补齐，绑定才有锚点。
	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM continue_requests WHERE task_id=? AND comment_id=?`,
		taskID, activityID).Scan(&exists); err != nil {
		return ContinueRequest{}, err
	}
	if exists == 0 {
		if err := insertContinueReq(ctx, tx, taskID, activityID, ContinueRequestQueued, body, author, now); err != nil {
			return ContinueRequest{}, err
		}
		if err := upsertCommentOutbox(ctx, tx, taskID, activityID, ContinueRequestQueued, "", "", now); err != nil {
			return ContinueRequest{}, err
		}
	}

	// 绑定过的留言不再移动 —— 重放同一条动作不能把话改投到别的节点。
	var boundRun, boundSession, boundStatus string
	if err := tx.QueryRowContext(ctx,
		`SELECT node_run_id, session_key, status FROM continue_requests WHERE task_id=? AND comment_id=?`,
		taskID, activityID).Scan(&boundRun, &boundSession, &boundStatus); err != nil {
		return ContinueRequest{}, err
	}
	if strings.TrimSpace(boundRun) != "" {
		if boundRun != runflowNodeID || (requestedSessionKey != "" && boundSession != requestedSessionKey) {
			return ContinueRequest{}, ErrCommentBindingConflict
		}
		return ContinueRequest{
			RequestID: activityID, TaskID: taskID, CommentID: activityID,
			Status: boundStatus, RunflowNodeID: boundRun, SessionKey: boundSession,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}, nil
	}

	var n RunflowNode
	if err := tx.QueryRowContext(ctx,
		`SELECT id, run_id, node_id, status, session_key, binding_version FROM workflow_node_runs WHERE id=?`,
		runflowNodeID).Scan(&n.ID, &n.RunID, &n.NodeID, &n.Status, &n.SessionKey, &n.BindingVersion); err != nil {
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
	switch n.Status {
	case RunflowNodeRunning:
		if strings.TrimSpace(n.SessionKey) == "" {
			return ContinueRequest{}, fmt.Errorf("%w: node %s is running but has no session yet", ErrCommentTargetNotActive, n.NodeID)
		}
	case RunflowNodePending, RunflowNodeQueued:
		// 尚无会话的待运行节点也能持久排队：绑定保留在命名的尝试上，等它
		// 真正启动并拿到会话后再由正常投递路径消费。
	default:
		return ContinueRequest{}, fmt.Errorf("%w: node %s is %s; send_to_node cannot deliver to this status", ErrCommentTargetNotActive, n.NodeID, n.Status)
	}
	targetSessionKey := n.SessionKey
	if requestedSessionKey != "" {
		var sessionAttempts int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM workflow_node_runs WHERE run_id=? AND node_id=? AND session_key=?`,
			runID, n.NodeID, requestedSessionKey).Scan(&sessionAttempts); err != nil {
			return ContinueRequest{}, err
		}
		if sessionAttempts == 0 {
			return ContinueRequest{}, fmt.Errorf("%w: session %s is not an attempt of node %s", ErrCommentTargetNotActive, requestedSessionKey, n.NodeID)
		}
		targetSessionKey = requestedSessionKey
	}

	if _, _, err := s.MessageQueueTx(tx).Enqueue(ctx, QueuedMessage{
		RootID: rootID, TaskID: taskID, RunflowID: runID, TargetKind: MessageTargetNode, NodeID: n.NodeID,
		TargetSessionKey: targetSessionKey, BindingVersion: n.BindingVersion, Body: body, IdempotencyKey: "node:" + activityID,
	}); err != nil {
		return ContinueRequest{}, err
	}
	b := workflowCommentBinding{RunID: runID, RunflowNodeID: n.ID, SessionKey: targetSessionKey, Status: ContinueRequestQueued}
	if err := s.updateCommentBindingTx(ctx, tx, taskID, activityID, b, now); err != nil {
		return ContinueRequest{}, err
	}
	if err := tx.Commit(); err != nil {
		return ContinueRequest{}, err
	}
	return ContinueRequest{
		RequestID: activityID, TaskID: taskID, CommentID: activityID,
		Status: b.Status, RunflowNodeID: n.ID, SessionKey: targetSessionKey,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}, nil
}
