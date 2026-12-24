package kanban

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 3a 收件索引与回执（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// message_queue 只保存尚未消费的待投递留言，确认消费即删行、不保留历史；
// 这个索引持久保存「已落库的请求 + 回执」，按稳定 request_id 幂等：
//   - 同一请求号同一载荷重传返回原收据（created=false），不重复入队/消费；
//   - 同一请求号不同载荷拒绝（ErrProjectInboxConflict）；
//   - 同一内容新请求号是新行，保留并独立消费。
// 收据状态区分 received（已落库、可回执）、consumed（已送入某个 turn）、
// processed（该 turn 已实际处理并留有证据）、revoked（终态撤权，不再消费/处理）。
// 普通会话/项目的收件索引 task_id 保持空串，绝不伪造 task_id。

type ProjectInboxScope struct {
	RootID     string `json:"root_id"`
	ProjectID  string `json:"project_id"`
	SessionKey string `json:"session_key"`
	TaskID     string `json:"task_id"`
}

type ProjectInboxRequest struct {
	RequestID      string
	Scope          ProjectInboxScope
	Body           string
	PayloadJSON    string
	BindingVersion int64
	// Queue 可选：任务内留言与收件索引在同一事务里复用现有 message_queue 入队。
	// 普通会话不得带 Queue，也不得借 Queue 伪造 task_id。
	Queue *QueuedMessage
}

// ProjectInboxTarget 是消费时的当前目标快照。收件索引按 scope + binding_version
// 隔离：旧目标换绑/解绑后的消费或重复投递不会落到新绑定上，也不会重开工。
type ProjectInboxTarget struct {
	RootID         string
	ProjectID      string
	SessionKey     string
	TaskID         string
	BindingVersion int64
}

type ProjectInboxConsume struct {
	RequestID string
	TurnID    string
	Target    ProjectInboxTarget
}

type ProjectInboxProcessRequest struct {
	RequestID string
	Evidence  string
}

type ProjectInboxState string

const (
	ProjectInboxReceived  ProjectInboxState = "received"
	ProjectInboxConsumed  ProjectInboxState = "consumed"
	ProjectInboxProcessed ProjectInboxState = "processed"
	ProjectInboxRevoked   ProjectInboxState = "revoked"
)

type ProjectInboxReceipt struct {
	RequestID       string            `json:"request_id"`
	RootID          string            `json:"root_id"`
	ProjectID       string            `json:"project_id"`
	SessionKey      string            `json:"session_key"`
	TaskID          string            `json:"task_id"`
	PayloadHash     string            `json:"payload_hash"`
	BindingVersion  int64             `json:"binding_version"`
	State           ProjectInboxState `json:"state"`
	TurnID          string            `json:"turn_id,omitempty"`
	ProcessEvidence string            `json:"process_evidence,omitempty"`
	RevokeReason    string            `json:"revoke_reason,omitempty"`
	QueueMessageID  string            `json:"queue_message_id,omitempty"`
	ReceivedAt      time.Time         `json:"received_at"`
	ConsumedAt      time.Time         `json:"consumed_at,omitempty"`
	ProcessedAt     time.Time         `json:"processed_at,omitempty"`
	RevokedAt       time.Time         `json:"revoked_at,omitempty"`
}

var (
	ErrProjectInboxInvalid        = errors.New("project inbox: invalid request")
	ErrProjectInboxConflict       = errors.New("project inbox: request id conflict")
	ErrProjectInboxNotFound       = errors.New("project inbox: request not found")
	ErrProjectInboxTargetMismatch = errors.New("project inbox: target mismatch")
	ErrProjectInboxRevoked        = errors.New("project inbox: request revoked")
	ErrProjectInboxNotConsumed    = errors.New("project inbox: request not consumed")
)

func projectInboxInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProjectInboxInvalid, fmt.Sprintf(format, args...))
}

const projectInboxColumns = `request_id, root_id, project_id, session_key, task_id, ` +
	`payload_hash, body, payload_json, binding_version, state, turn_id, process_evidence, ` +
	`revoke_reason, queue_message_id, queue_target_kind, queue_runflow_id, queue_node_id, ` +
	`queue_node_run_id, queue_binding_version, queue_target_session_key, ` +
	`received_at, consumed_at, processed_at, revoked_at`

const schemaProjectInboxDDL = `
CREATE TABLE IF NOT EXISTS project_inbox_messages (
  request_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  payload_hash TEXT NOT NULL,
  body TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '',
  binding_version INTEGER NOT NULL DEFAULT 0 CHECK (binding_version >= 0),
  state TEXT NOT NULL DEFAULT 'received' CHECK (state IN ('received','consumed','processed','revoked')),
  turn_id TEXT NOT NULL DEFAULT '',
  process_evidence TEXT NOT NULL DEFAULT '',
  revoke_reason TEXT NOT NULL DEFAULT '',
  queue_message_id TEXT NOT NULL DEFAULT '',
  queue_target_kind TEXT NOT NULL DEFAULT '',
  queue_runflow_id TEXT NOT NULL DEFAULT '',
  queue_node_id TEXT NOT NULL DEFAULT '',
  queue_node_run_id TEXT NOT NULL DEFAULT '',
  queue_binding_version INTEGER NOT NULL DEFAULT 0,
  queue_target_session_key TEXT NOT NULL DEFAULT '',
  received_at TEXT NOT NULL,
  consumed_at TEXT NOT NULL DEFAULT '',
  processed_at TEXT NOT NULL DEFAULT '',
  revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_project_inbox_scope
  ON project_inbox_messages(root_id, project_id, session_key, task_id, state, received_at);
`

// MigrateProjectMessagingSchema 幂等建立 3a 收件索引与独立 outbox 迁移所需的表。
// 共享迁移总入口可复用本函数；TaskStore 迁移在独立 outbox 收尾处也会调用。
func MigrateProjectMessagingSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("project messaging schema requires database")
	}
	if _, err := db.Exec(schemaProjectInboxDDL); err != nil {
		return fmt.Errorf("project inbox: create schema: %w", err)
	}
	if _, err := db.Exec(schemaProjectDeliveryDDL); err != nil {
		return fmt.Errorf("project delivery: create schema: %w", err)
	}
	return nil
}

func normalizeProjectInboxScope(scope ProjectInboxScope) ProjectInboxScope {
	scope.RootID = strings.TrimSpace(scope.RootID)
	scope.ProjectID = strings.TrimSpace(scope.ProjectID)
	scope.SessionKey = strings.TrimSpace(scope.SessionKey)
	scope.TaskID = strings.TrimSpace(scope.TaskID)
	return scope
}

func validateProjectInboxScope(scope ProjectInboxScope) error {
	if scope.RootID == "" {
		return projectInboxInvalid("root id required")
	}
	if scope.ProjectID == "" && scope.SessionKey == "" && scope.TaskID == "" {
		return projectInboxInvalid("project, session or task scope required")
	}
	return nil
}

func normalizeProjectInboxTarget(target ProjectInboxTarget) ProjectInboxTarget {
	target.RootID = strings.TrimSpace(target.RootID)
	target.ProjectID = strings.TrimSpace(target.ProjectID)
	target.SessionKey = strings.TrimSpace(target.SessionKey)
	target.TaskID = strings.TrimSpace(target.TaskID)
	return target
}

func validateProjectInboxTarget(target ProjectInboxTarget) error {
	if target.RootID == "" {
		return projectInboxInvalid("target root id required")
	}
	if target.ProjectID == "" && target.SessionKey == "" && target.TaskID == "" {
		return projectInboxInvalid("target project, session or task scope required")
	}
	if target.BindingVersion < 0 {
		return projectInboxInvalid("binding version must not be negative")
	}
	return nil
}

// normalizeProjectInboxRequest 规范化入参并派生内容指纹。调用方重传同一请求
// 必须携带同一个请求号与同一载荷；Queue 的稳定入队键缺省由请求号派生。
func normalizeProjectInboxRequest(req ProjectInboxRequest) (ProjectInboxRequest, string, error) {
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID == "" {
		return ProjectInboxRequest{}, "", projectInboxInvalid("request id required")
	}
	req.Scope = normalizeProjectInboxScope(req.Scope)
	if err := validateProjectInboxScope(req.Scope); err != nil {
		return ProjectInboxRequest{}, "", err
	}
	if strings.TrimSpace(req.Body) == "" {
		return ProjectInboxRequest{}, "", projectInboxInvalid("body required")
	}
	if req.BindingVersion < 0 {
		return ProjectInboxRequest{}, "", projectInboxInvalid("binding version must not be negative")
	}
	if req.Queue != nil {
		if req.Scope.TaskID == "" {
			return ProjectInboxRequest{}, "", projectInboxInvalid("message queue requires task scope; ordinary sessions must not fabricate task id")
		}
		queue, err := normalizeProjectInboxQueue(req, *req.Queue)
		if err != nil {
			return ProjectInboxRequest{}, "", err
		}
		req.Queue = &queue
	}
	hash, err := projectInboxRequestHash(req)
	if err != nil {
		return ProjectInboxRequest{}, "", err
	}
	return req, hash, nil
}

func normalizeProjectInboxQueue(req ProjectInboxRequest, queue QueuedMessage) (QueuedMessage, error) {
	if strings.TrimSpace(queue.RootID) == "" {
		queue.RootID = req.Scope.RootID
	}
	if strings.TrimSpace(queue.TaskID) == "" {
		queue.TaskID = req.Scope.TaskID
	}
	queue = normalizeQueuedMessage(queue)
	if queue.RootID != req.Scope.RootID || queue.TaskID != req.Scope.TaskID {
		return QueuedMessage{}, projectInboxInvalid("queue root/task must match request scope")
	}
	if strings.TrimSpace(queue.Body) == "" {
		queue.Body = req.Body
	} else if queue.Body != req.Body {
		return QueuedMessage{}, projectInboxInvalid("queue body must match request body")
	}
	if queue.PayloadJSON == "" {
		queue.PayloadJSON = req.PayloadJSON
	} else if queue.PayloadJSON != req.PayloadJSON {
		return QueuedMessage{}, projectInboxInvalid("queue payload must match request payload")
	}
	if queue.IdempotencyKey == "" {
		queue.IdempotencyKey = "request:" + req.RequestID
	}
	if err := validateQueuedMessage(queue); err != nil {
		return QueuedMessage{}, fmt.Errorf("%w: %w", ErrProjectInboxInvalid, err)
	}
	return queue, nil
}

type projectInboxQueueHash struct {
	Present          bool   `json:"present"`
	RootID           string `json:"root_id"`
	TaskID           string `json:"task_id"`
	RunflowID        string `json:"runflow_id"`
	TargetKind       string `json:"target_kind"`
	NodeID           string `json:"node_id"`
	NodeRunID        string `json:"node_run_id"`
	TargetSessionKey string `json:"target_session_key"`
	BindingVersion   int64  `json:"binding_version"`
	State            string `json:"state"`
	Body             string `json:"body"`
	PayloadJSON      string `json:"payload_json"`
	IdempotencyKey   string `json:"idempotency_key"`
}

type projectInboxRequestContent struct {
	RootID         string                `json:"root_id"`
	ProjectID      string                `json:"project_id"`
	SessionKey     string                `json:"session_key"`
	TaskID         string                `json:"task_id"`
	Body           string                `json:"body"`
	PayloadJSON    string                `json:"payload_json"`
	BindingVersion int64                 `json:"binding_version"`
	Queue          projectInboxQueueHash `json:"queue"`
}

func projectInboxRequestHash(req ProjectInboxRequest) (string, error) {
	content := projectInboxRequestContent{
		RootID: req.Scope.RootID, ProjectID: req.Scope.ProjectID,
		SessionKey: req.Scope.SessionKey, TaskID: req.Scope.TaskID,
		Body: req.Body, PayloadJSON: req.PayloadJSON, BindingVersion: req.BindingVersion,
	}
	if req.Queue != nil {
		q := req.Queue
		content.Queue = projectInboxQueueHash{
			Present: true, RootID: q.RootID, TaskID: q.TaskID, RunflowID: q.RunflowID,
			TargetKind: q.TargetKind, NodeID: q.NodeID, NodeRunID: q.NodeRunID,
			TargetSessionKey: q.TargetSessionKey, BindingVersion: q.BindingVersion,
			State: string(q.State), Body: q.Body, PayloadJSON: q.PayloadJSON,
			IdempotencyKey: q.IdempotencyKey,
		}
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("project inbox: hash request: %w", err)
	}
	return projectPayloadHash(string(raw)), nil
}

func sameProjectInboxTarget(row ProjectInboxReceipt, target ProjectInboxTarget) bool {
	if row.RootID != target.RootID || row.ProjectID != target.ProjectID ||
		row.TaskID != target.TaskID || row.BindingVersion != target.BindingVersion {
		return false
	}
	// 收件时目标会话已确定的，只能在同一会话消费；留空表示接收时尚未绑定
	// （与现有队列的 target_session_key='' 语义一致）。
	return row.SessionKey == "" || row.SessionKey == target.SessionKey
}
