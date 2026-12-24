package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 3d 用户直接干预与断线补送（G-WTQ）。
//
// HTTP/WebSocket 人类消息把给 Worker 的原文留在原会话路径；这里只登记干预事实：
// 真实用户、Task、委托代次（RunflowNode + binding/execution generation）与正文哈希。
// 同一事务内推进本地输入版本并写入 Router 待通知引用。Router 通知只含引用和元数据，
// 不含原文。instruction/stop 形成本地 pending fence，断线时也先挡住相关旧动作；
// consultation 只记 observed，不形成 fence，也不改变委托。

const (
	DirectInterventionKindInstruction  = "instruction"
	DirectInterventionKindConsultation = "consultation"
	DirectInterventionKindStop         = "stop"

	DirectInterventionSourceHTTP      = "http"
	DirectInterventionSourceWebSocket = "websocket"

	DirectInterventionStatePending  = "pending"
	DirectInterventionStateObserved = "observed"
	DirectInterventionStateJudged   = "judged"

	DirectInterventionControlApplied = "applied"
)

var (
	ErrDirectInterventionInvalid     = errors.New("direct intervention: invalid input")
	ErrDirectInterventionConflict    = errors.New("direct intervention: intervention id conflict")
	ErrDirectInterventionNotFound    = errors.New("direct intervention: not found")
	ErrDirectInterventionUnavailable = errors.New("direct intervention: router link unavailable")
)

type DirectInterventionTarget struct {
	RootID         string
	TaskID         string
	SessionKey     string
	RunflowID      string
	RunflowNodeID  string
	NodeID         string
	BindingVersion int64
	ExecutionGen   int64
}

type DirectInterventionInput struct {
	InterventionID string
	RootID         string
	TaskID         string
	SessionKey     string
	RunflowID      string
	RunflowNodeID  string
	NodeID         string
	UserID         string
	Source         string
	Kind           string
	BindingVersion int64
	ExecutionGen   int64
	// Body 只用于计算哈希，绝不写入干预账本或 Router 通知。
	Body string
	At   time.Time
}

type DirectIntervention struct {
	InterventionID string
	RootID         string
	TaskID         string
	SessionKey     string
	RunflowID      string
	RunflowNodeID  string
	NodeID         string
	UserID         string
	Source         string
	Kind           string
	BindingVersion int64
	ExecutionGen   int64
	BodyHash       string
	InputVersion   int64
	State          string
	ControlState   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type DirectInterventionAction struct {
	RootID        string
	TaskID        string
	SessionKey    string
	RunflowID     string
	RunflowNodeID string
}

type DirectInterventionActionDecision struct {
	Allowed                bool
	BlockingInterventionID string
}

type ProjectInterventionStore struct {
	db   *sql.DB
	link ProjectInterventionRouterLink
	now  func() time.Time
}

func NewProjectInterventionStore(db *sql.DB, link ProjectInterventionRouterLink) *ProjectInterventionStore {
	return &ProjectInterventionStore{db: db, link: link, now: time.Now}
}

// ProjectInterventions 供 TaskStore 复用数据库连接；Router 链路可在装配时通过
// SetProjectInterventionRouterLink 注册，未注册时只落本地账本、不触达链路。
func (s *TaskStore) ProjectInterventions() *ProjectInterventionStore {
	if s == nil {
		return &ProjectInterventionStore{}
	}
	store := NewProjectInterventionStore(s.db, nil)
	if link, ok := projectInterventionLinks.Load(s.db); ok {
		store.link = link.(ProjectInterventionRouterLink)
	}
	if s.now != nil {
		store.now = s.now
	}
	return store
}

func (s *TaskStore) SetProjectInterventionRouterLink(link ProjectInterventionRouterLink) {
	if s == nil || s.db == nil {
		return
	}
	if link == nil {
		projectInterventionLinks.Delete(s.db)
		return
	}
	projectInterventionLinks.Store(s.db, link)
}

func (s *ProjectInterventionStore) SetRouterLink(link ProjectInterventionRouterLink) {
	if s != nil {
		s.link = link
	}
}

func (s *ProjectInterventionStore) clockNow() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *ProjectInterventionStore) Record(ctx context.Context, input DirectInterventionInput) (DirectIntervention, bool, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return DirectIntervention{}, false, err
	}
	in, err := normalizeDirectInterventionInput(input)
	if err != nil {
		return DirectIntervention{}, false, err
	}
	bodyHash := projectInterventionBodyHash(in.Body)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: begin tx: %w", err)
	}
	defer tx.Rollback()

	if existing, found, err := loadDirectInterventionTx(ctx, tx, in.InterventionID); err != nil {
		return DirectIntervention{}, false, err
	} else if found {
		if !directInterventionInputMatches(existing, in, bodyHash) {
			return DirectIntervention{}, false, fmt.Errorf("%w: %s", ErrDirectInterventionConflict, in.InterventionID)
		}
		return existing, false, nil
	}

	var current int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT version FROM project_intervention_input_versions WHERE root_id=? AND task_id=?), 0)`,
		in.RootID, in.TaskID).Scan(&current); err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: load input version: %w", err)
	}
	next := current + 1
	state := DirectInterventionStatePending
	if in.Kind == DirectInterventionKindConsultation {
		state = DirectInterventionStateObserved
	}
	now := formatProjectTime(in.At)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_intervention_input_versions (root_id, task_id, version, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT(root_id, task_id) DO UPDATE SET version=excluded.version, updated_at=excluded.updated_at`,
		in.RootID, in.TaskID, next, now); err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: advance input version: %w", err)
	}
	rec := DirectIntervention{
		InterventionID: in.InterventionID, RootID: in.RootID, TaskID: in.TaskID,
		SessionKey: in.SessionKey, RunflowID: in.RunflowID, RunflowNodeID: in.RunflowNodeID,
		NodeID: in.NodeID, UserID: in.UserID, Source: in.Source, Kind: in.Kind,
		BindingVersion: in.BindingVersion, ExecutionGen: in.ExecutionGen,
		BodyHash: bodyHash, InputVersion: next, State: state, CreatedAt: in.At, UpdatedAt: in.At,
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_direct_interventions (
  intervention_id, root_id, task_id, session_key, runflow_id, runflow_node_id, node_id,
  user_id, source, kind, binding_version, execution_gen, body_hash, input_version,
  state, control_state, created_at, updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'',?,?)`,
		rec.InterventionID, rec.RootID, rec.TaskID, rec.SessionKey, rec.RunflowID,
		rec.RunflowNodeID, rec.NodeID, rec.UserID, rec.Source, rec.Kind,
		rec.BindingVersion, rec.ExecutionGen, rec.BodyHash, rec.InputVersion,
		rec.State, now, now); err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: insert: %w", err)
	}
	if err := insertProjectInterventionRouterRefTx(ctx, tx, rec, now); err != nil {
		return DirectIntervention{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: commit: %w", err)
	}
	return rec, true, nil
}

func directInterventionInputMatches(rec DirectIntervention, in DirectInterventionInput, bodyHash string) bool {
	return rec.RootID == in.RootID && rec.TaskID == in.TaskID && rec.SessionKey == in.SessionKey &&
		rec.RunflowID == in.RunflowID && rec.RunflowNodeID == in.RunflowNodeID &&
		rec.NodeID == in.NodeID && rec.UserID == in.UserID && rec.Source == in.Source &&
		rec.Kind == in.Kind && rec.BindingVersion == in.BindingVersion &&
		rec.ExecutionGen == in.ExecutionGen && rec.BodyHash == bodyHash
}

const directInterventionColumns = `intervention_id, root_id, task_id, session_key, runflow_id, ` +
	`runflow_node_id, node_id, user_id, source, kind, binding_version, execution_gen, ` +
	`body_hash, input_version, state, control_state, created_at, updated_at`

func scanDirectIntervention(scan func(...any) error) (DirectIntervention, error) {
	var rec DirectIntervention
	var created, updated string
	if err := scan(&rec.InterventionID, &rec.RootID, &rec.TaskID, &rec.SessionKey,
		&rec.RunflowID, &rec.RunflowNodeID, &rec.NodeID, &rec.UserID, &rec.Source,
		&rec.Kind, &rec.BindingVersion, &rec.ExecutionGen, &rec.BodyHash,
		&rec.InputVersion, &rec.State, &rec.ControlState, &created, &updated); err != nil {
		return DirectIntervention{}, err
	}
	rec.CreatedAt = parseProjectTime(created)
	rec.UpdatedAt = parseProjectTime(updated)
	return rec, nil
}

type projectInterventionQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadDirectInterventionTx(ctx context.Context, q projectInterventionQuerier, interventionID string) (DirectIntervention, bool, error) {
	rec, err := scanDirectIntervention(q.QueryRowContext(ctx,
		`SELECT `+directInterventionColumns+` FROM project_direct_interventions WHERE intervention_id=?`,
		interventionID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return DirectIntervention{}, false, nil
	}
	if err != nil {
		return DirectIntervention{}, false, fmt.Errorf("direct intervention: load: %w", err)
	}
	return rec, true, nil
}

func (s *ProjectInterventionStore) Get(ctx context.Context, interventionID string) (DirectIntervention, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return DirectIntervention{}, err
	}
	interventionID = strings.TrimSpace(interventionID)
	rec, found, err := loadDirectInterventionTx(ctx, s.db, interventionID)
	if err != nil {
		return DirectIntervention{}, err
	}
	if !found {
		return DirectIntervention{}, fmt.Errorf("%w: %s", ErrDirectInterventionNotFound, interventionID)
	}
	return rec, nil
}

func (s *ProjectInterventionStore) List(ctx context.Context, rootID, taskID string) ([]DirectIntervention, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	query := `SELECT ` + directInterventionColumns + ` FROM project_direct_interventions WHERE 1=1`
	var args []any
	if rootID = strings.TrimSpace(rootID); rootID != "" {
		query += ` AND root_id=?`
		args = append(args, rootID)
	}
	if taskID = strings.TrimSpace(taskID); taskID != "" {
		query += ` AND task_id=?`
		args = append(args, taskID)
	}
	query += ` ORDER BY created_at ASC, input_version ASC, intervention_id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("direct intervention: list: %w", err)
	}
	defer rows.Close()
	var out []DirectIntervention
	for rows.Next() {
		rec, err := scanDirectIntervention(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("direct intervention: scan: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("direct intervention: iterate: %w", err)
	}
	return out, nil
}

// CheckAction 在本地判断某个旧派发/重试是否与尚未被 Router 判读的直接干预冲突。
// 只拦同一 Task 内命中同一 RunflowNode 或同一 Worker 会话的动作；任务级动作保守拦截；
// 无关节点/会话/任务以及纯咨询一律放行。
func (s *ProjectInterventionStore) CheckAction(ctx context.Context, action DirectInterventionAction) (DirectInterventionActionDecision, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return DirectInterventionActionDecision{}, err
	}
	rootID := strings.TrimSpace(action.RootID)
	taskID := strings.TrimSpace(action.TaskID)
	if rootID == "" || taskID == "" {
		return DirectInterventionActionDecision{Allowed: true}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT intervention_id, runflow_id, runflow_node_id, session_key
FROM project_direct_interventions
WHERE root_id=? AND task_id=? AND state=? AND kind IN (?, ?)
ORDER BY input_version DESC`, rootID, taskID, DirectInterventionStatePending,
		DirectInterventionKindInstruction, DirectInterventionKindStop)
	if err != nil {
		return DirectInterventionActionDecision{}, fmt.Errorf("direct intervention: check action: %w", err)
	}
	defer rows.Close()
	actionSession := strings.TrimSpace(action.SessionKey)
	actionNode := strings.TrimSpace(action.RunflowNodeID)
	taskLevel := actionSession == "" && actionNode == ""
	for rows.Next() {
		var id, runflowID, nodeID, sessionKey string
		if err := rows.Scan(&id, &runflowID, &nodeID, &sessionKey); err != nil {
			return DirectInterventionActionDecision{}, fmt.Errorf("direct intervention: scan action fence: %w", err)
		}
		matched := taskLevel
		if actionNode != "" && nodeID != "" && actionNode == nodeID {
			matched = true
		}
		if actionSession != "" && sessionKey == actionSession {
			matched = true
		}
		if matched {
			return DirectInterventionActionDecision{Allowed: false, BlockingInterventionID: id}, nil
		}
	}
	if err := rows.Err(); err != nil {
		return DirectInterventionActionDecision{}, fmt.Errorf("direct intervention: iterate fences: %w", err)
	}
	return DirectInterventionActionDecision{Allowed: true}, nil
}

// MarkJudged 表示 Router 已判读该干预，解除其本地 fence。幂等；咨询保持 observed。
func (s *ProjectInterventionStore) MarkJudged(ctx context.Context, interventionID string) (DirectIntervention, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return DirectIntervention{}, err
	}
	interventionID = strings.TrimSpace(interventionID)
	rec, found, err := loadDirectInterventionTx(ctx, s.db, interventionID)
	if err != nil {
		return DirectIntervention{}, err
	}
	if !found {
		return DirectIntervention{}, fmt.Errorf("%w: %s", ErrDirectInterventionNotFound, interventionID)
	}
	if rec.State != DirectInterventionStatePending {
		return rec, nil
	}
	now := formatProjectTime(s.clockNow())
	if _, err := s.db.ExecContext(ctx, `
UPDATE project_direct_interventions SET state=?, updated_at=? WHERE intervention_id=? AND state=?`,
		DirectInterventionStateJudged, now, interventionID, DirectInterventionStatePending); err != nil {
		return DirectIntervention{}, fmt.Errorf("direct intervention: mark judged: %w", err)
	}
	rec.State = DirectInterventionStateJudged
	rec.UpdatedAt = parseProjectTime(now)
	return rec, nil
}

func insertProjectInterventionRouterRefTx(ctx context.Context, tx *sql.Tx, rec DirectIntervention, now string) error {
	notification := DirectInterventionNotification{
		NotificationID: projectInterventionNotificationID(rec.InterventionID),
		InterventionID: rec.InterventionID, RootID: rec.RootID, TaskID: rec.TaskID,
		SessionKey: rec.SessionKey, RunflowID: rec.RunflowID, RunflowNodeID: rec.RunflowNodeID,
		NodeID: rec.NodeID, UserID: rec.UserID, Source: rec.Source, Kind: rec.Kind,
		BindingVersion: rec.BindingVersion, ExecutionGen: rec.ExecutionGen,
		BodyHash: rec.BodyHash, InputVersion: rec.InputVersion, State: rec.State,
		CreatedAt: rec.CreatedAt,
	}
	raw, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("direct intervention: encode router notification: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_intervention_router_refs (
  notification_id, intervention_id, root_id, task_id, session_key, kind,
  state, payload_json, body_hash, attempts, receipt_json, last_error,
  created_at, updated_at, delivered_at
) VALUES (?,?,?,?,?,?,'pending',?,?,0,'','',?,?,'')`,
		notification.NotificationID, rec.InterventionID, rec.RootID, rec.TaskID,
		rec.SessionKey, rec.Kind, string(raw), rec.BodyHash, now, now); err != nil {
		return fmt.Errorf("direct intervention: insert router ref: %w", err)
	}
	return nil
}
