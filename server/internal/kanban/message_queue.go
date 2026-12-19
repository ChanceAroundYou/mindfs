package kanban

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// QueuedMessage 是 message_queue 的单条待投递留言。表里只保存尚未确认消费的
// 留言：确认消费即删除，不保留发送历史或多级投递状态。
type QueuedMessage struct {
	ID               string
	RootID           string
	TaskID           string
	RunflowID        string
	TargetKind       string
	NodeID           string
	TargetSessionKey string
	// BindingVersion 是入队时目标会话绑定的版本，用于隔离旧绑定与切换后的
	// 新会话；每次解绑/切换后调用方必须递增目标绑定版本。0 表示首次绑定前
	// （例如等待首次 session 建立）的快照。
	BindingVersion int64
	Body           string
	IdempotencyKey string
	CreatedAt      time.Time
}

const (
	MessageTargetRouter = "router"
	MessageTargetNode   = "node"
)

var (
	// ErrQueuedMessageInvalid 表示队列入参缺少必填字段或目标不合法。
	ErrQueuedMessageInvalid = errors.New("invalid queued message")
	// ErrQueuedMessageConflict 表示同一任务内复用了幂等键，但消息载荷不一致。
	ErrQueuedMessageConflict = errors.New("queued message idempotency conflict")
)

// MessageTarget 标识「按目标 FIFO」消费时的当前目标快照。TaskID/Kind/RunflowID/NodeID
// 决定逻辑队列；SessionKey 与 BindingVersion 是当前绑定事实，用于隔离已
// 解绑、已切换或旧版本绑定的留言，避免投递给新会话。
type MessageTarget struct {
	RunflowID      string
	TaskID         string
	Kind           string
	NodeID         string
	SessionKey     string
	BindingVersion int64
}

// messageQueueDDL 由 schema 主线接入 kanban schema，本文件不自行建表。
// seq 只保证持久化的入队顺序（按目标 FIFO），不表达投递状态。
const messageQueueDDL = `
CREATE TABLE IF NOT EXISTS message_queue (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  runflow_id TEXT NOT NULL DEFAULT '',
  target_kind TEXT NOT NULL CHECK (target_kind IN ('router', 'node')),
  node_id TEXT NOT NULL DEFAULT '',
  target_session_key TEXT NOT NULL DEFAULT '',
  binding_version INTEGER NOT NULL DEFAULT 0 CHECK (binding_version >= 0),
  body TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (task_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_message_queue_target_fifo
  ON message_queue(task_id, target_kind, runflow_id, node_id, binding_version, seq);
`

func messageQueueInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrQueuedMessageInvalid, fmt.Sprintf(format, args...))
}

func validateMessageQueueKind(kind, runflowID, nodeID string) error {
	switch kind {
	case MessageTargetRouter:
		if runflowID != "" {
			return messageQueueInvalid("router target must not specify runflow id")
		}
		if nodeID != "" {
			return messageQueueInvalid("router target must not have node id")
		}
	case MessageTargetNode:
		if runflowID == "" {
			return messageQueueInvalid("node target requires runflow id")
		}
		if nodeID == "" {
			return messageQueueInvalid("node target requires node id")
		}
	default:
		return messageQueueInvalid("unknown target kind %q", kind)
	}
	return nil
}

func normalizeQueuedMessage(msg QueuedMessage) QueuedMessage {
	msg.ID = strings.TrimSpace(msg.ID)
	msg.RootID = strings.TrimSpace(msg.RootID)
	msg.TaskID = strings.TrimSpace(msg.TaskID)
	msg.RunflowID = strings.TrimSpace(msg.RunflowID)
	msg.TargetKind = strings.TrimSpace(msg.TargetKind)
	msg.NodeID = strings.TrimSpace(msg.NodeID)
	msg.TargetSessionKey = strings.TrimSpace(msg.TargetSessionKey)
	msg.IdempotencyKey = strings.TrimSpace(msg.IdempotencyKey)
	return msg
}

func validateQueuedMessage(msg QueuedMessage) error {
	if msg.RootID == "" {
		return messageQueueInvalid("root id required")
	}
	if msg.TaskID == "" {
		return messageQueueInvalid("task id required")
	}
	if msg.IdempotencyKey == "" {
		return messageQueueInvalid("idempotency key required")
	}
	if strings.TrimSpace(msg.Body) == "" {
		return messageQueueInvalid("body required")
	}
	if msg.BindingVersion < 0 {
		return messageQueueInvalid("binding version must not be negative")
	}
	return validateMessageQueueKind(msg.TargetKind, msg.RunflowID, msg.NodeID)
}

func normalizeMessageTarget(target MessageTarget) (MessageTarget, error) {
	target.TaskID = strings.TrimSpace(target.TaskID)
	target.RunflowID = strings.TrimSpace(target.RunflowID)
	target.Kind = strings.TrimSpace(target.Kind)
	target.NodeID = strings.TrimSpace(target.NodeID)
	target.SessionKey = strings.TrimSpace(target.SessionKey)
	if target.TaskID == "" {
		return MessageTarget{}, messageQueueInvalid("target task id required")
	}
	if target.BindingVersion < 0 {
		return MessageTarget{}, messageQueueInvalid("binding version must not be negative")
	}
	if err := validateMessageQueueKind(target.Kind, target.RunflowID, target.NodeID); err != nil {
		return MessageTarget{}, err
	}
	return target, nil
}

func sameQueuedMessagePayload(a, b QueuedMessage) bool {
	return a.RootID == b.RootID &&
		a.TaskID == b.TaskID &&
		a.RunflowID == b.RunflowID &&
		a.TargetKind == b.TargetKind &&
		a.NodeID == b.NodeID &&
		a.TargetSessionKey == b.TargetSessionKey &&
		a.BindingVersion == b.BindingVersion &&
		a.Body == b.Body
}
