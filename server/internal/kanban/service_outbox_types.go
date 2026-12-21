package kanban

import (
	"errors"
	"time"
)

var (
	// ErrOutboxCommentConflict 表示同一 (task, comment) 换了 author/body。
	ErrOutboxCommentConflict = errors.New("comment id conflict")
	// ErrOutboxNotFound 表示请求的 ContinueRequest/RunflowNode 不存在。
	ErrOutboxNotFound = errors.New("outbox record not found")
)

// ContinueRequest / Outbox / RunflowNode 状态（spec「留言、steer 与队列行为」§2/§3）。
const (
	OutboxRecorded           = "recorded"
	OutboxDeliveryPending    = "delivery_pending"
	OutboxSteerSent          = "steer_sent"
	OutboxSteerConfirmed     = "steer_confirmed" // 仅真实协议回执
	OutboxQueued             = "queued"          // FIFO 排队
	OutboxConsumed           = "consumed"
	OutboxDeliveryFailed     = "delivery_failed"
	OutboxUnknown            = "unknown" // 超时无法判定，永不自动重放
	OutboxBlocked            = "blocked" // 终态/取消未消费，needs-user
	OutboxNeedsUser          = "needs_user"
	OutboxSteerActionPending = "steer_pending" // 仅内部：等待 steer 判定
	OutboxActive             = "active"        // RunflowNode 正在执行
	OutboxFinished           = "finished"      // RunflowNode 已完成
)

// ContinueRequestRecord 是 continue_requests 行的内存形态。
type ContinueRequestRecord struct {
	ID             string
	TaskID         string
	CommentID      string
	RootID         string
	RunflowNodeID  string
	SessionKey     string
	Message        string
	Author         string
	WorkflowChoice string
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// PrevAttemptID 历史 attempt 模型时代的重试链接（显式重试时写入），
	// 唯一节点模型后不再产生新值；保留字段只为读出旧 continue_requests 行。
	PrevAttemptID string
}

// RunflowNodeRecord 是 node_runs 行的内存形态。
//
// Attempt 只服务 legacy node_runs 影子行（WP-03 兼容，该表仍是 attempt 模型）；
// canonical runflow_nodes 唯一节点模型没有 attempt，workflow 来源的记录为 0。
type RunflowNodeRecord struct {
	ID         string
	TaskID     string
	RootID     string
	SessionKey string
	Status     string
	Attempt    int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// OutboxItem 是 outbox_items 行的内存形态。
type OutboxItem struct {
	ID            string
	TaskID        string
	RequestID     string
	RunflowNodeID string
	SessionKey    string
	Message       string
	Status        string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// OutboxService 只读投影与恢复入口：continue_requests / outbox_items 的
// 唯一写入口是 TaskStore.PostComment 及其队列状态方法（见 workflow_comments.go），
// 这里不再保留第二套投递引擎。
type OutboxService struct {
	Store *TaskStore
}
