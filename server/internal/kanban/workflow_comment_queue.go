package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// G-WTQ：留言投递的唯一存储是 message_queue。本文件是 node 通道的留言原语，
// 取代已退役的 continue_requests / outbox_items：
//
//   - 一条用户留言对应一条 node 通道队列行，投递 ID = commentQueueID(commentID)，
//     幂等键 "node:"+commentID（与 send_to_node 显式通道共用；Router 通道用
//     "comment:"+commentID，两条通道靠幂等键前缀区分，不会撞 UNIQUE(task_id, key)）。
//   - 「还没送达的原因」由 message_queue.state 表达（queued / pending_phase /
//     needs_user / unknown）。送达即删行；表里永远只有未消费的留言。
//   - 绑定事实就是队列行自己的 runflow_id / node_id / target_session_key /
//     binding_version，不再有第二份投影。
//
// ContinueRequest 仍然作为跨层 DTO 存在（收敛引擎、路由投递、测试都按它取值），
// 但它的每个字段都从队列行派生，不再有对应的表。

// ErrCommentNotFound 表示这条留言已经不在队列里：已确认消费、已撤销或被阻塞。
var ErrCommentNotFound = errors.New("comment not queued")

// commentQueueID 给一条留言生成稳定的投递 ID。沿用旧投影表的主键约定
// （request_id = comment_id）：留言 id 全局唯一。
func commentQueueID(commentID string) string { return "mq-" + commentID }

// commentQueueKey 是 node 通道的幂等键。
func commentQueueKey(commentID string) string { return "node:" + commentID }

// taskRootIDTx 读任务的 root_id，入队时要填。
func taskRootIDTx(ctx context.Context, tx *sql.Tx, taskID string) (string, error) {
	var rootID string
	if err := tx.QueryRowContext(ctx, `SELECT root_id FROM tasks WHERE id=?`, taskID).Scan(&rootID); err != nil {
		return "", err
	}
	return rootID, nil
}

// ensureCommentQueueRow 把一条留言放进 node 通道（未绑定快照）。已存在则原样
// 返回既有行，不覆盖它的绑定或 state。
func (s *TaskStore) ensureCommentQueueRow(ctx context.Context, tx *sql.Tx, taskID, commentID, body string) (QueuedMessage, error) {
	// 先读：已经绑定的行不能被「未绑定快照」再入队一次，那会被判幂等冲突。
	if existing, err := s.getCommentMessageTx(ctx, tx, taskID, commentID); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrCommentNotFound) {
		return QueuedMessage{}, err
	}
	rootID, err := taskRootIDTx(ctx, tx, taskID)
	if err != nil {
		return QueuedMessage{}, err
	}
	queue := s.MessageQueueTx(tx)
	if _, _, err := queue.Enqueue(ctx, QueuedMessage{
		ID:             commentQueueID(commentID),
		RootID:         rootID,
		TaskID:         taskID,
		TargetKind:     MessageTargetNode,
		State:          MessageStateQueued,
		Body:           body,
		IdempotencyKey: commentQueueKey(commentID),
		CreatedAt:      s.now().UTC(),
	}); err != nil {
		return QueuedMessage{}, err
	}
	return queue.GetMessage(ctx, commentQueueID(commentID))
}

// commentBindingFromMessage 把一条未消费的队列行折成绑定快照。state 直接映射到
// ContinueRequest 的状态常量，跨层调用方不需要知道队列细节。
//
// RunflowNodeID 取 node_run_id（绑定的那次 attempt）；没记就退回 node_id。
func commentBindingFromMessage(taskID string, msg QueuedMessage) workflowCommentBinding {
	nodeRunID := msg.NodeRunID
	if nodeRunID == "" {
		nodeRunID = msg.NodeID
	}
	return workflowCommentBinding{
		RunflowNodeID: nodeRunID,
		SessionKey:    msg.TargetSessionKey,
		Status:        commentStatusFromState(msg.State),
	}
}

// commentStatusFromState 是 message_queue.state 到 ContinueRequest 状态的映射。
func commentStatusFromState(state MessageState) string {
	switch state {
	case MessageStatePendingPhase:
		return ContinueRequestPendingPhase
	case MessageStateNeedsUser:
		return ContinueRequestNeedsUser
	case MessageStateBlocked:
		return ContinueRequestBlocked
	case MessageStateUnknown:
		return CommentStatusUnknown
	default:
		return ContinueRequestQueued
	}
}

// commentStateFromStatus 是反向映射；只有这五种状态会留在队列里，终态一律删行。
func commentStateFromStatus(status string) (MessageState, bool) {
	switch status {
	case ContinueRequestQueued:
		return MessageStateQueued, true
	case ContinueRequestPendingPhase:
		return MessageStatePendingPhase, true
	case ContinueRequestNeedsUser:
		return MessageStateNeedsUser, true
	case ContinueRequestBlocked:
		return MessageStateBlocked, true
	case CommentStatusUnknown:
		return MessageStateUnknown, true
	default:
		return "", false
	}
}

// getCommentMessage 取一条留言的队列行。找不到返回 ErrCommentNotFound。
func (s *TaskStore) getCommentMessage(ctx context.Context, taskID, commentID string) (QueuedMessage, error) {
	queue := s.MessageQueue()
	msg, err := queue.findByIdempotencyKey(ctx, taskID, commentQueueKey(commentID))
	if err != nil {
		if errors.Is(err, ErrMessageNotFound) || errors.Is(err, sql.ErrNoRows) {
			return QueuedMessage{}, ErrCommentNotFound
		}
		return QueuedMessage{}, err
	}
	return msg, nil
}

// getCommentMessageTx 是同一事务内的版本。
func (s *TaskStore) getCommentMessageTx(ctx context.Context, tx *sql.Tx, taskID, commentID string) (QueuedMessage, error) {
	queue := s.MessageQueueTx(tx)
	msg, err := queue.findByIdempotencyKey(ctx, taskID, commentQueueKey(commentID))
	if err != nil {
		if errors.Is(err, ErrMessageNotFound) || errors.Is(err, sql.ErrNoRows) {
			return QueuedMessage{}, ErrCommentNotFound
		}
		return QueuedMessage{}, err
	}
	return msg, nil
}

// setCommentBindingTx 把留言改绑到 b 并把 task_activities 的 run/node 关联补齐。
func (s *TaskStore) setCommentBindingTx(ctx context.Context, tx *sql.Tx, taskID, commentID string, b workflowCommentBinding) error {
	state, ok := commentStateFromStatus(b.Status)
	if !ok {
		return nil // 终态由调用方删行，不改绑
	}
	queue := s.MessageQueueTx(tx)
	bindingVersion := int64(0)
	runID, nodeID, sessionKey := "", "", ""
	// 队列目标必须「全绑」或「全不绑」：有节点就得有 run，没节点就不留 run 残留。
	// node_id 存图节点 id（投递目标用它匹配），attempt 身份另存 node_run_id。
	if b.RunflowNodeID != "" {
		runID = b.RunID
		nodeID = runflowGraphNodeIDTx(ctx, tx, b.RunflowNodeID)
		sessionKey = b.SessionKey
		bindingVersion = runflowNodeBindingVersionTx(ctx, tx, b.RunflowNodeID)
		if nodeID == "" {
			nodeID = b.RunflowNodeID
		}
	}
	retargeted, err := queue.RetargetMessage(ctx, commentQueueID(commentID),
		runID, nodeID, b.RunflowNodeID, sessionKey, bindingVersion, state)
	if err != nil {
		return err
	}
	if !retargeted {
		return ErrCommentNotFound
	}
	// 兼容旧库（只影响旧行）：新运行时的留言没有 task_activities 行，这条
	// UPDATE 无匹配行、是 no-op；只有历史留言才需要补 run/node 关联供审计回查。
	if b.RunflowNodeID != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_activities SET run_id=?, node_run_id=? WHERE task_id=? AND id=?`,
			b.RunID, b.RunflowNodeID, taskID, commentID); err != nil {
			return err
		}
	}
	return nil
}

// runflowNodeBindingVersionTx 取一次 attempt 的会话绑定版本，用于隔离旧绑定。
func runflowNodeBindingVersionTx(ctx context.Context, q rowQuerier, runflowNodeID string) int64 {
	var version int64
	_ = q.QueryRowContext(ctx,
		`SELECT binding_version FROM runflow_nodes WHERE id=?`, runflowNodeID).Scan(&version)
	return version
}

// commentQueueRunflowNodeTx 把一条队列行的绑定快照解成具体一次 attempt 的
// runflow_nodes.id。队列行只存图节点 id —— 投递目标按 (run, node, binding,
// session) 匹配，attempt 身份必须反查。解不出来返回空串，意思是这条留言还没
// 落到具体 attempt（等唯一活动分支，或 pending_phase）。
// rowQuerier 让同一个查询既能跑在事务里，也能跑在裸库上。
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func commentQueueRunflowNodeTx(ctx context.Context, q rowQuerier, runID, graphNodeID string, bindingVersion int64, sessionKey string) string {
	runID, graphNodeID = strings.TrimSpace(runID), strings.TrimSpace(graphNodeID)
	if runID == "" || graphNodeID == "" {
		return ""
	}
	// 先按完整绑定快照找那次 attempt；快照里的会话可能还没落到 runflow_nodes
	// 上（重试刚建、会话未绑），那就退回只按 binding_version 认。
	var id string
	err := q.QueryRowContext(ctx,
		`SELECT id FROM runflow_nodes WHERE run_id=? AND node_id=? AND binding_version=? AND session_key=?
		 ORDER BY updated_at DESC, id DESC LIMIT 1`,
		runID, graphNodeID, bindingVersion, sessionKey).Scan(&id)
	if err == nil {
		return id
	}
	err = q.QueryRowContext(ctx,
		`SELECT id FROM runflow_nodes WHERE run_id=? AND node_id=? AND binding_version=?
		 ORDER BY updated_at DESC, id DESC LIMIT 1`,
		runID, graphNodeID, bindingVersion).Scan(&id)
	if err != nil {
		return ""
	}
	return id
}

// commentQueueRunflowNodeIDTx 用队列行自己的绑定快照解出 attempt 身份。
func commentQueueRunflowNodeIDTx(ctx context.Context, tx *sql.Tx, msg QueuedMessage) string {
	return commentQueueRunflowNodeTx(ctx, tx, msg.RunflowID, msg.NodeID, msg.BindingVersion, msg.TargetSessionKey)
}

// runflowGraphNodeIDTx 取一次 attempt 所属的图节点 id。
func runflowGraphNodeIDTx(ctx context.Context, q rowQuerier, runflowNodeID string) string {
	var nodeID string
	_ = q.QueryRowContext(ctx, `SELECT node_id FROM runflow_nodes WHERE id=?`, runflowNodeID).Scan(&nodeID)
	return nodeID
}

// discardCommentTx 删除一条留言的队列行（确认消费 / 撤销）。
func discardCommentMessage(ctx context.Context, store *TaskStore, tx *sql.Tx, taskID, commentID string) error {
	queue := store.MessageQueueTx(tx)
	_, err := queue.DiscardMessage(ctx, commentQueueID(commentID))
	return err
}

// blockCommentMessageTx 把留言标成 blocked 并留在队列里。blocked 是用户裁定过的
// 终局，行不能删：删掉就等于「这条留言不存在」，撤不回与「别复活成 pending_phase」
// 两条不变量都跟着丢。目标清空，它不再被收敛引擎投出去。
func blockCommentMessageTx(ctx context.Context, store *TaskStore, tx *sql.Tx, taskID, commentID string) error {
	queue := store.MessageQueueTx(tx)
	_, err := queue.RetargetMessage(ctx, commentQueueID(commentID), "", "", "", "", 0, MessageStateBlocked)
	return err
}

// openCommentStates 是收敛引擎可见的状态：还没送达、还在等绑定或等用户。
var openCommentStates = []string{
	string(MessageStateQueued), string(MessageStatePendingPhase),
}

// listOpenCommentsTx 列出某任务尚未送达、可被收敛引擎绑定的留言。
func listOpenCommentsTx(ctx context.Context, tx *sql.Tx, taskID string) ([]QueuedMessage, error) {
	args := make([]any, 0, len(openCommentStates))
	for _, s := range openCommentStates {
		args = append(args, s)
	}
	rows, err := tx.QueryContext(ctx, `
SELECT `+messageQueueColumns+` FROM message_queue
WHERE task_id=? AND target_kind=? AND state IN (`+placeholders(len(openCommentStates))+`)
ORDER BY seq ASC`, append([]any{taskID, MessageTargetNode}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueuedMessage
	for rows.Next() {
		msg, err := scanQueuedMessage(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	parts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, "?")
	}
	return strings.Join(parts, ", ")
}

// commentActivityBody 读留言正文。只服务旧数据兼容路径（BindCommentToActiveRunflowNode
// 等旧入口）；新运行时的正文真值是 message_queue.body。
func commentActivityBody(ctx context.Context, tx *sql.Tx, taskID, commentID string) (string, error) {
	var body string
	err := tx.QueryRowContext(ctx, `SELECT body FROM task_activities WHERE task_id=? AND id=?`, taskID, commentID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCommentNotFound
	}
	return body, err
}

// commentQueueAttemptID 取 node_run_id；存量行没记时才用反查兜底。
func commentQueueAttemptID(nodeRunID string, resolve func() string) string {
	if nodeRunID != "" {
		return nodeRunID
	}
	return resolve()
}
