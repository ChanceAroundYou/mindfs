package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Project Router 3a 发送端独立 outbox（G-WTQ）。
//
// 发送前先在本地事务里落 pending 记录，再经链路把同一个 ProjectInboxRequest
// 交给接收端 Receive。接收端落库成功后才回执；回执丢失时本地保持 pending，
// 重发沿用稳定 request_id，接收端去重只消费一次。重连补发前先查目标收据
// （若链路支持回执查询）；已 delivered 的记录重发不再触达链路。冲突或结果
// 不可知（如同请求号异内容）冻结为 unknown，不自动重发；unknown 逐项用
// ReconcileUnknown 查询原收据，查不到就继续保留 unknown，不平铺转用户待办。

type ProjectDeliveryState string

const (
	ProjectDeliveryPending   ProjectDeliveryState = "pending"
	ProjectDeliveryDelivered ProjectDeliveryState = "delivered"
	ProjectDeliveryUnknown   ProjectDeliveryState = "unknown"
)

type ProjectDeliveryLink interface {
	ProjectMessageLinkAvailable() bool
	DeliverProjectMessage(ctx context.Context, req ProjectInboxRequest) (ProjectInboxReceipt, error)
}

// ProjectDeliveryReceiptLink 是链路可选的收据查询能力；补发前先按稳定请求号
// 查接收端是否已有落库记录，避免不必要的重传。
type ProjectDeliveryReceiptLink interface {
	LookupProjectMessageReceipt(ctx context.Context, requestID string) (ProjectInboxReceipt, bool, error)
}

type ProjectDeliveryRecord struct {
	RequestID   string
	Request     ProjectInboxRequest
	RootID      string
	ProjectID   string
	SessionKey  string
	TaskID      string
	PayloadHash string
	State       ProjectDeliveryState
	Attempts    int
	Receipt     ProjectInboxReceipt
	ReceiptJSON string
	LastError   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeliveredAt time.Time
}

type ProjectDeliveryResult struct {
	Delivered int
	Pending   int
	Unknown   int
}

var (
	ErrProjectDeliveryUnavailable = errors.New("project delivery: target unavailable")
	ErrProjectDeliveryUnknown     = errors.New("project delivery: outcome unknown")
	ErrProjectDeliveryLookup      = errors.New("project delivery: receipt lookup unsupported")
	ErrProjectDeliveryInvalid     = errors.New("project delivery: invalid record state")
)

const projectDeliveryColumns = `request_id, root_id, project_id, session_key, task_id, ` +
	`payload_hash, request_json, state, attempts, receipt_json, last_error, ` +
	`created_at, updated_at, delivered_at`

const schemaProjectDeliveryDDL = `
CREATE TABLE IF NOT EXISTS project_delivery_outbox (
  request_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  payload_hash TEXT NOT NULL,
  request_json TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','delivered','unknown')),
  attempts INTEGER NOT NULL DEFAULT 0,
  receipt_json TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  delivered_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_project_delivery_outbox_state
  ON project_delivery_outbox(state, created_at);
`

type ProjectDeliveryStore struct {
	db   *sql.DB
	link ProjectDeliveryLink
	now  func() time.Time
}

var (
	projectDeliveryMigrateMu sync.Mutex
	projectDeliveryMigrated  = map[*sql.DB]struct{}{}
)

func NewProjectDeliveryStore(db *sql.DB, link ProjectDeliveryLink) *ProjectDeliveryStore {
	return &ProjectDeliveryStore{db: db, link: link, now: time.Now}
}

// ProjectDelivery 供 TaskStore 复用其数据库连接与时钟。
func (s *TaskStore) ProjectDelivery(link ProjectDeliveryLink) *ProjectDeliveryStore {
	store := NewProjectDeliveryStore(s.db, link)
	if s.now != nil {
		store.now = s.now
	}
	return store
}

func (d *ProjectDeliveryStore) clockNow() time.Time {
	if d != nil && d.now != nil {
		return d.now().UTC()
	}
	return time.Now().UTC()
}

func (d *ProjectDeliveryStore) ensureSchema() error {
	if d == nil || d.db == nil {
		return errors.New("project delivery: store not initialized")
	}
	projectDeliveryMigrateMu.Lock()
	_, done := projectDeliveryMigrated[d.db]
	projectDeliveryMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := d.db.Exec(schemaProjectDeliveryDDL); err != nil {
		return fmt.Errorf("project delivery: ensure schema: %w", err)
	}
	projectDeliveryMigrateMu.Lock()
	projectDeliveryMigrated[d.db] = struct{}{}
	projectDeliveryMigrateMu.Unlock()
	return nil
}

type projectDeliveryStoredQueue struct {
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

type projectDeliveryStoredRequest struct {
	RequestID      string                      `json:"request_id"`
	Scope          ProjectInboxScope           `json:"scope"`
	Body           string                      `json:"body"`
	PayloadJSON    string                      `json:"payload_json"`
	BindingVersion int64                       `json:"binding_version"`
	Queue          *projectDeliveryStoredQueue `json:"queue,omitempty"`
}

func encodeProjectDeliveryRequest(req ProjectInboxRequest) (string, error) {
	stored := projectDeliveryStoredRequest{
		RequestID: req.RequestID, Scope: req.Scope, Body: req.Body,
		PayloadJSON: req.PayloadJSON, BindingVersion: req.BindingVersion,
	}
	if req.Queue != nil {
		stored.Queue = &projectDeliveryStoredQueue{
			RootID: req.Queue.RootID, TaskID: req.Queue.TaskID, RunflowID: req.Queue.RunflowID,
			TargetKind: req.Queue.TargetKind, NodeID: req.Queue.NodeID, NodeRunID: req.Queue.NodeRunID,
			TargetSessionKey: req.Queue.TargetSessionKey, BindingVersion: req.Queue.BindingVersion,
			State: string(req.Queue.State), Body: req.Queue.Body, PayloadJSON: req.Queue.PayloadJSON,
			IdempotencyKey: req.Queue.IdempotencyKey,
		}
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return "", fmt.Errorf("project delivery: encode request: %w", err)
	}
	return string(raw), nil
}

func decodeProjectDeliveryRequest(raw string) (ProjectInboxRequest, error) {
	var stored projectDeliveryStoredRequest
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return ProjectInboxRequest{}, fmt.Errorf("project delivery: decode request: %w", err)
	}
	req := ProjectInboxRequest{
		RequestID: stored.RequestID, Scope: stored.Scope, Body: stored.Body,
		PayloadJSON: stored.PayloadJSON, BindingVersion: stored.BindingVersion,
	}
	if stored.Queue != nil {
		q := stored.Queue
		req.Queue = &QueuedMessage{
			RootID: q.RootID, TaskID: q.TaskID, RunflowID: q.RunflowID,
			TargetKind: q.TargetKind, NodeID: q.NodeID, NodeRunID: q.NodeRunID,
			TargetSessionKey: q.TargetSessionKey, BindingVersion: q.BindingVersion,
			State: MessageState(q.State), Body: q.Body, PayloadJSON: q.PayloadJSON,
			IdempotencyKey: q.IdempotencyKey,
		}
	}
	return req, nil
}

func scanProjectDeliveryRecord(scan func(dest ...any) error) (ProjectDeliveryRecord, error) {
	var record ProjectDeliveryRecord
	var state, requestJSON, receiptJSON, created, updated, delivered string
	if err := scan(
		&record.RequestID, &record.RootID, &record.ProjectID, &record.SessionKey,
		&record.TaskID, &record.PayloadHash, &requestJSON, &state, &record.Attempts,
		&receiptJSON, &record.LastError, &created, &updated, &delivered,
	); err != nil {
		return ProjectDeliveryRecord{}, err
	}
	record.Request, _ = decodeProjectDeliveryRequest(requestJSON)
	record.State = ProjectDeliveryState(state)
	record.ReceiptJSON = receiptJSON
	if strings.TrimSpace(receiptJSON) != "" {
		if err := json.Unmarshal([]byte(receiptJSON), &record.Receipt); err != nil {
			return ProjectDeliveryRecord{}, fmt.Errorf("project delivery: decode receipt: %w", err)
		}
	}
	record.CreatedAt = parseProjectTime(created)
	record.UpdatedAt = parseProjectTime(updated)
	record.DeliveredAt = parseProjectTime(delivered)
	return record, nil
}

func (d *ProjectDeliveryStore) loadRecord(ctx context.Context, requestID string) (ProjectDeliveryRecord, error) {
	row := d.db.QueryRowContext(ctx, `SELECT `+projectDeliveryColumns+` FROM project_delivery_outbox WHERE request_id = ?`, requestID)
	record, err := scanProjectDeliveryRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDeliveryRecord{}, fmt.Errorf("%w: %s", ErrProjectInboxNotFound, requestID)
	}
	if err != nil {
		return ProjectDeliveryRecord{}, fmt.Errorf("project delivery: load record: %w", err)
	}
	return record, nil
}
