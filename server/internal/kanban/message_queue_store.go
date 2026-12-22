package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type messageQueueExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// MessageQueueStore 是 QueuedMessage 的 SQLite 简单持久队列。
// 并发消费由调用方按目标互斥；存储层的确认消费用带目标归属条件的原子
// 条件删除（CAS），因此重复/过期/错目标的确认不会删掉别的留言。
type MessageQueueStore struct {
	exec messageQueueExecer
	now  func() time.Time
}

func NewMessageQueueStore(db *sql.DB) *MessageQueueStore {
	return &MessageQueueStore{exec: db, now: time.Now}
}

// WithTx 返回复用同一 SQL 事务的队列视图；入队与确认消费可与其他业务写入
// 在同一事务内提交或回滚。
func (q *MessageQueueStore) WithTx(tx *sql.Tx) *MessageQueueStore {
	now := time.Now
	if q != nil && q.now != nil {
		now = q.now
	}
	return &MessageQueueStore{exec: tx, now: now}
}

// MessageQueue 供 TaskStore 复用其数据库连接与时钟。
func (s *TaskStore) MessageQueue() *MessageQueueStore {
	q := NewMessageQueueStore(s.db)
	if s.now != nil {
		q.now = s.now
	}
	return q
}

// MessageQueueTx 供 TaskStore 在既有事务中读写队列。
func (s *TaskStore) MessageQueueTx(tx *sql.Tx) *MessageQueueStore {
	return s.MessageQueue().WithTx(tx)
}

const messageQueueColumns = `id, root_id, task_id, runflow_id, target_kind, node_id, ` +
	`node_run_id, target_session_key, binding_version, state, body, payload_json, idempotency_key, created_at`

const messageQueueSelect = `SELECT ` + messageQueueColumns + ` FROM message_queue`

const messageQueueTargetWhere = `task_id=? AND target_kind=? AND runflow_id=? AND node_id=? ` +
	`AND binding_version=? AND (target_session_key='' OR target_session_key=?)`

const messageQueueOrder = ` ORDER BY seq ASC`

func (q *MessageQueueStore) clockNow() time.Time {
	if q != nil && q.now != nil {
		return q.now()
	}
	return time.Now()
}

func (q *MessageQueueStore) execer() (messageQueueExecer, error) {
	if q == nil || q.exec == nil {
		return nil, errors.New("message queue: store not initialized")
	}
	return q.exec, nil
}

// Enqueue 幂等入队。同一 task 内同 idempotency_key 且载荷相同时返回已存在的
// 行（created=false）与稳定投递 ID；载荷不同返回 ErrQueuedMessageConflict。
// id 为空时生成全新稳定 ID，created_at 为空时使用存储时钟。
func (q *MessageQueueStore) Enqueue(ctx context.Context, msg QueuedMessage) (QueuedMessage, bool, error) {
	exec, err := q.execer()
	if err != nil {
		return QueuedMessage{}, false, err
	}
	msg = normalizeQueuedMessage(msg)
	if err := validateQueuedMessage(msg); err != nil {
		return QueuedMessage{}, false, err
	}
	if msg.ID == "" {
		msg.ID = newID("qmsg")
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = q.clockNow()
	}
	msg.CreatedAt = msg.CreatedAt.UTC()

	res, err := exec.ExecContext(ctx, `
INSERT INTO message_queue (
  id, root_id, task_id, runflow_id, target_kind, node_id, node_run_id,
  target_session_key, binding_version, state, body, payload_json, idempotency_key, created_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(task_id, idempotency_key) DO NOTHING`,
		msg.ID, msg.RootID, msg.TaskID, msg.RunflowID, msg.TargetKind, msg.NodeID, msg.NodeRunID,
		msg.TargetSessionKey, msg.BindingVersion, string(msg.State), msg.Body, msg.PayloadJSON, msg.IdempotencyKey,
		msg.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return QueuedMessage{}, false, fmt.Errorf("message queue: enqueue: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return QueuedMessage{}, false, fmt.Errorf("message queue: enqueue affected: %w", err)
	}
	if affected > 0 {
		return msg, true, nil
	}

	existing, err := q.findByIdempotencyKey(ctx, msg.TaskID, msg.IdempotencyKey)
	if err != nil {
		return QueuedMessage{}, false, fmt.Errorf("message queue: load idempotent row: %w", err)
	}
	if !sameQueuedMessagePayload(existing, msg) {
		return QueuedMessage{}, false, fmt.Errorf("%w: task %s key %s",
			ErrQueuedMessageConflict, msg.TaskID, msg.IdempotencyKey)
	}
	return existing, false, nil
}

func (q *MessageQueueStore) findByIdempotencyKey(ctx context.Context, taskID, key string) (QueuedMessage, error) {
	exec, err := q.execer()
	if err != nil {
		return QueuedMessage{}, err
	}
	row := exec.QueryRowContext(ctx, messageQueueSelect+
		` WHERE task_id=? AND idempotency_key=? LIMIT 1`, taskID, key)
	msg, err := scanQueuedMessage(row.Scan)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return QueuedMessage{}, fmt.Errorf("message queue: idempotency row not found: %w", err)
		}
		return QueuedMessage{}, err
	}
	return msg, nil
}

// FetchByIdempotencyKey 返回幂等键对应的已存在留言；不存在时返回
// ErrQueuedMessageNotFound，调用方据此区分「新入队」与「重复投递」。
func (q *MessageQueueStore) FetchByIdempotencyKey(ctx context.Context, taskID, key string) (QueuedMessage, error) {
	msg, err := q.findByIdempotencyKey(ctx, taskID, key)
	if err != nil && errors.Is(err, sql.ErrNoRows) {
		return QueuedMessage{}, ErrQueuedMessageNotFound
	}
	return msg, err
}

// ListConversationMessages 按入队顺序列出某任务全部 router 目标的对话留言
// （任意留存 state；已被消费/撤销的行不在表里）。state 非空时只返回该 state。
func (q *MessageQueueStore) ListConversationMessages(ctx context.Context, taskID, state string) ([]QueuedMessage, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, messageQueueInvalid("task id required")
	}
	exec, err := q.execer()
	if err != nil {
		return nil, err
	}
	query := messageQueueSelect + ` WHERE task_id=? AND target_kind=?`
	args := []any{taskID, MessageTargetRouter}
	if state = strings.TrimSpace(state); state != "" {
		query += ` AND state=?`
		args = append(args, state)
	}
	query += messageQueueOrder
	return collectQueuedMessages(ctx, exec, query, args...)
}

// NextPending 返回目标逻辑队列中最老的、与当前绑定快照兼容的待投递留言。
// 只有 state=queued 的行可被投递：pending_phase / needs_user / unknown 都
// 停在原地等绑定或人工处理，不能被自动重发。
// 目标会话键非空时只匹配 targeting 同一会话或尚未固定会话的留言；已切换到
// 其他绑定版本的旧留言不会被返回。没有待投递留言时返回 (nil, nil)。
func (q *MessageQueueStore) NextPending(ctx context.Context, target MessageTarget) (*QueuedMessage, error) {
	target, err := normalizeMessageTarget(target)
	if err != nil {
		return nil, err
	}
	exec, err := q.execer()
	if err != nil {
		return nil, err
	}
	row := exec.QueryRowContext(ctx, messageQueueSelect+` WHERE `+messageQueueTargetWhere+
		` AND state=?`+messageQueueOrder+` LIMIT 1`,
		target.TaskID, target.Kind, target.RunflowID, target.NodeID, target.BindingVersion, target.SessionKey,
		string(MessageStateQueued))
	msg, err := scanQueuedMessage(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("message queue: next pending: %w", err)
	}
	return &msg, nil
}

// ListPending 按入队顺序列出某任务的所有待投递留言（用于重启恢复/检查）。
// taskID 为空时返回所有任务的待投递留言。
func (q *MessageQueueStore) ListPending(ctx context.Context, taskID string) ([]QueuedMessage, error) {
	exec, err := q.execer()
	if err != nil {
		return nil, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return collectQueuedMessages(ctx, exec, messageQueueSelect+messageQueueOrder)
	}
	return collectQueuedMessages(ctx, exec, messageQueueSelect+` WHERE task_id=?`+messageQueueOrder, taskID)
}

// ListPendingForTarget 按目标 FIFO 顺序列出与目标及其当前绑定快照兼容的、
// 可直接投递（state=queued）的全部留言，不消费任何行。
func (q *MessageQueueStore) ListPendingForTarget(ctx context.Context, target MessageTarget) ([]QueuedMessage, error) {
	target, err := normalizeMessageTarget(target)
	if err != nil {
		return nil, err
	}
	exec, err := q.execer()
	if err != nil {
		return nil, err
	}
	return collectQueuedMessages(ctx, exec, messageQueueSelect+` WHERE `+messageQueueTargetWhere+` AND state=?`+messageQueueOrder,
		target.TaskID, target.Kind, target.RunflowID, target.NodeID, target.BindingVersion, target.SessionKey,
		string(MessageStateQueued))
}

func collectQueuedMessages(ctx context.Context, exec messageQueueExecer, query string, args ...any) ([]QueuedMessage, error) {
	rows, err := exec.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("message queue: list pending: %w", err)
	}
	defer rows.Close()
	var out []QueuedMessage
	for rows.Next() {
		msg, err := scanQueuedMessage(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("message queue: scan pending: %w", err)
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("message queue: iterate pending: %w", err)
	}
	return out, nil
}

// ConfirmConsumed 在确认投递成功后删除留言。删除条件同时校验投递 ID 与目标
// 归属（任务/目标类型/节点/绑定版本/会话快照），是原子 CAS：消息已确认、
// 目标归属不匹配或绑定已切换时返回 false 且不修改行。
func (q *MessageQueueStore) ConfirmConsumed(ctx context.Context, id string, target MessageTarget) (bool, error) {
	exec, err := q.execer()
	if err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, messageQueueInvalid("message id required")
	}
	target, err = normalizeMessageTarget(target)
	if err != nil {
		return false, err
	}
	res, err := exec.ExecContext(ctx, `
DELETE FROM message_queue
WHERE id=? AND `+messageQueueTargetWhere,
		id, target.TaskID, target.Kind, target.RunflowID, target.NodeID, target.BindingVersion, target.SessionKey)
	if err != nil {
		return false, fmt.Errorf("message queue: confirm consumed: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("message queue: confirm affected: %w", err)
	}
	return affected == 1, nil
}

// ClearTarget 删除某个逻辑目标（任务 + 类型 + 运行图 + 节点）的全部待投递留言，用于
// 节点删除或显式解绑会话；不区分绑定版本与会话。
func (q *MessageQueueStore) ClearTarget(ctx context.Context, target MessageTarget) (int64, error) {
	exec, err := q.execer()
	if err != nil {
		return 0, err
	}
	target, err = normalizeMessageTarget(target)
	if err != nil {
		return 0, err
	}
	res, err := exec.ExecContext(ctx, `
DELETE FROM message_queue
WHERE task_id=? AND target_kind=? AND runflow_id=? AND node_id=?`,
		target.TaskID, target.Kind, target.RunflowID, target.NodeID)
	if err != nil {
		return 0, fmt.Errorf("message queue: clear target: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("message queue: clear target affected: %w", err)
	}
	return affected, nil
}

// ClearStale 在绑定版本推进或会话切换后清理该目标下不再兼容的旧留言：
// 绑定版本不等于当前版本的行，以及显式指向其他会话的行。当前目标会话为空
// 时，显式指向任何会话的行都视为旧绑定。它不触碰其他目标或任务。
func (q *MessageQueueStore) ClearStale(ctx context.Context, target MessageTarget) (int64, error) {
	target, err := normalizeMessageTarget(target)
	if err != nil {
		return 0, err
	}
	exec, err := q.execer()
	if err != nil {
		return 0, err
	}
	res, err := exec.ExecContext(ctx, `
DELETE FROM message_queue
WHERE task_id=? AND target_kind=? AND runflow_id=? AND node_id=?
  AND (binding_version<>? OR (target_session_key<>'' AND target_session_key<>?))`,
		target.TaskID, target.Kind, target.RunflowID, target.NodeID, target.BindingVersion, target.SessionKey)
	if err != nil {
		return 0, fmt.Errorf("message queue: clear stale: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("message queue: clear stale affected: %w", err)
	}
	return affected, nil
}

// ClearTask 删除某任务所有目标的待投递留言，用于任务删除收尾。
func (q *MessageQueueStore) ClearTask(ctx context.Context, taskID string) (int64, error) {
	exec, err := q.execer()
	if err != nil {
		return 0, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return 0, messageQueueInvalid("task id required")
	}
	res, err := exec.ExecContext(ctx, `DELETE FROM message_queue WHERE task_id=?`, taskID)
	if err != nil {
		return 0, fmt.Errorf("message queue: clear task: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("message queue: clear task affected: %w", err)
	}
	return affected, nil
}

// GetMessage 按投递 ID 取一条尚未消费的留言。找不到返回 ErrMessageNotFound。
func (q *MessageQueueStore) GetMessage(ctx context.Context, id string) (QueuedMessage, error) {
	exec, err := q.execer()
	if err != nil {
		return QueuedMessage{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return QueuedMessage{}, messageQueueInvalid("message id required")
	}
	row := exec.QueryRowContext(ctx, messageQueueSelect+` WHERE id=? LIMIT 1`, id)
	msg, err := scanQueuedMessage(row.Scan)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return QueuedMessage{}, fmt.Errorf("%w: %s", ErrMessageNotFound, id)
		}
		return QueuedMessage{}, err
	}
	return msg, nil
}

// RetargetMessage 把一条未消费留言改绑到新的目标快照并落到新 state。
// 节点目标要么完整绑定（runflow + node）要么完全不绑定，与 Enqueue 同一约束。
// RetargetMessage 改一条留言的投递目标。nodeRunID 是这条留言绑到哪一次 attempt
// （runflow_nodes.id）：nodeID 存图节点 id 供投递匹配，attempt 身份必须另存。
func (q *MessageQueueStore) RetargetMessage(ctx context.Context, id, runflowID, nodeID, nodeRunID, sessionKey string, bindingVersion int64, state MessageState) (bool, error) {
	exec, err := q.execer()
	if err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, messageQueueInvalid("message id required")
	}
	runflowID = strings.TrimSpace(runflowID)
	nodeID = strings.TrimSpace(nodeID)
	sessionKey = strings.TrimSpace(sessionKey)
	if (runflowID == "") != (nodeID == "") {
		return false, messageQueueInvalid("node target must specify both runflow id and node id, or neither")
	}
	if bindingVersion < 0 {
		return false, messageQueueInvalid("binding version must not be negative")
	}
	switch state {
	case MessageStateQueued, MessageStatePendingPhase, MessageStateNeedsUser, MessageStateBlocked, MessageStateUnknown:
	default:
		return false, messageQueueInvalid("unknown message state %q", state)
	}
	res, err := exec.ExecContext(ctx, `
UPDATE message_queue
SET runflow_id=?, node_id=?, node_run_id=?, target_session_key=?, binding_version=?, state=?
WHERE id=?`,
		runflowID, nodeID, strings.TrimSpace(nodeRunID), sessionKey, bindingVersion, string(state), id)
	if err != nil {
		return false, fmt.Errorf("message queue: retarget: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("message queue: retarget affected: %w", err)
	}
	return affected == 1, nil
}

// SetMessageState 只改留言的 state（例如恢复后标 unknown），不动目标绑定。
func (q *MessageQueueStore) SetMessageState(ctx context.Context, id string, state MessageState) (bool, error) {
	exec, err := q.execer()
	if err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, messageQueueInvalid("message id required")
	}
	switch state {
	case MessageStateQueued, MessageStatePendingPhase, MessageStateNeedsUser, MessageStateBlocked, MessageStateUnknown:
	default:
		return false, messageQueueInvalid("unknown message state %q", state)
	}
	res, err := exec.ExecContext(ctx, `UPDATE message_queue SET state=? WHERE id=?`, string(state), id)
	if err != nil {
		return false, fmt.Errorf("message queue: set state: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("message queue: set state affected: %w", err)
	}
	return affected == 1, nil
}

// DiscardMessage 删除一条留言。留言已不在队列时返回 (false, nil)。
func (q *MessageQueueStore) DiscardMessage(ctx context.Context, id string) (bool, error) {
	exec, err := q.execer()
	if err != nil {
		return false, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, messageQueueInvalid("message id required")
	}
	res, err := exec.ExecContext(ctx, `DELETE FROM message_queue WHERE id=?`, id)
	if err != nil {
		return false, fmt.Errorf("message queue: discard: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("message queue: discard affected: %w", err)
	}
	return affected == 1, nil
}

func scanQueuedMessage(scan func(dest ...any) error) (QueuedMessage, error) {
	var msg QueuedMessage
	var createdAt string
	if err := scan(&msg.ID, &msg.RootID, &msg.TaskID, &msg.RunflowID, &msg.TargetKind,
		&msg.NodeID, &msg.NodeRunID, &msg.TargetSessionKey, &msg.BindingVersion, &msg.State,
		&msg.Body, &msg.PayloadJSON, &msg.IdempotencyKey, &createdAt); err != nil {
		return QueuedMessage{}, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return QueuedMessage{}, fmt.Errorf("message queue: parse created_at %q: %w", createdAt, err)
	}
	msg.CreatedAt = parsed.UTC()
	return msg, nil
}
