package kanban

// Project Router 3b 指令顺序账本（G-WTQ）。
//
// 每个任务的用户要求与普通会话操作都分配单调递增序号；新要求会让较早的未解释
// 要求失效（superseded），但正文与哈希保留在账本里。恢复扫描只把最新且未被
// Router 决策解释的任务留言交给 Router，旧指令不再重派。冲突动作在新要求尚未
// 被某个 RouterDecision 判读前被拒绝。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ProjectInstructionSourceUserMessage = "user_message"
	ProjectInstructionSourceSessionOp   = "session_op"

	ProjectInstructionStatePending    = "pending"
	ProjectInstructionStateExplained  = "explained"
	ProjectInstructionStateSuperseded = "superseded"
	ProjectInstructionStateObserved   = "observed"
)

var (
	ErrProjectInstructionConflict = errors.New("project instruction: newer unexplained requirement blocks conflicting action")
	ErrProjectInstructionInvalid  = errors.New("project instruction: invalid input")
)

type ProjectInstructionChange struct {
	RootID         string
	TaskID         string
	Seq            int64
	MessageID      string
	IdempotencyKey string
	Source         string
	Body           string
	BodyHash       string
	State          string
	SupersededBy   int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type ProjectInstructionInput struct {
	RootID         string
	TaskID         string
	MessageID      string
	IdempotencyKey string
	Source         string
	Body           string
	At             time.Time
}

type ProjectInstructionStore struct {
	db *sql.DB
}

func NewProjectInstructionStore(db *sql.DB) *ProjectInstructionStore {
	return &ProjectInstructionStore{db: db}
}

func (s *TaskStore) ProjectInstructions() *ProjectInstructionStore {
	if s == nil {
		return &ProjectInstructionStore{}
	}
	return NewProjectInstructionStore(s.db)
}

func projectInstructionBodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func normalizeProjectInstructionInput(in ProjectInstructionInput) (ProjectInstructionInput, error) {
	in.RootID = strings.TrimSpace(in.RootID)
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.MessageID = strings.TrimSpace(in.MessageID)
	in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	in.Source = strings.TrimSpace(in.Source)
	if in.Source == "" {
		in.Source = ProjectInstructionSourceUserMessage
	}
	if in.RootID == "" || in.TaskID == "" {
		return in, fmt.Errorf("%w: root_id and task_id required", ErrProjectInstructionInvalid)
	}
	if in.IdempotencyKey == "" {
		if in.MessageID != "" {
			in.IdempotencyKey = "msg:" + in.MessageID
		} else {
			return in, fmt.Errorf("%w: message_id or idempotency_key required", ErrProjectInstructionInvalid)
		}
	}
	if in.At.IsZero() {
		in.At = time.Now().UTC()
	} else {
		in.At = in.At.UTC()
	}
	return in, nil
}

// RecordChange 幂等登记一次指令变化并分配任务内新序号。同一 idempotency_key
// 重放返回既有行，不重复推进版本。新的用户要求把此前 pending 的用户要求标为
// superseded（保留正文与哈希）；普通会话操作只推进版本，不遮蔽未解释要求。
func (s *ProjectInstructionStore) RecordChange(ctx context.Context, in ProjectInstructionInput) (ProjectInstructionChange, error) {
	if s == nil || s.db == nil {
		return ProjectInstructionChange{}, errors.New("project instruction: store not initialized")
	}
	in, err := normalizeProjectInstructionInput(in)
	if err != nil {
		return ProjectInstructionChange{}, err
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return ProjectInstructionChange{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectInstructionChange{}, fmt.Errorf("project instruction: begin tx: %w", err)
	}
	defer tx.Rollback()

	if existing, found, err := loadProjectInstructionByKey(ctx, tx, in.RootID, in.TaskID, in.IdempotencyKey); err != nil {
		return ProjectInstructionChange{}, err
	} else if found {
		return existing, nil
	}
	var current int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT version FROM project_task_versions WHERE root_id=? AND task_id=?), 0)`,
		in.RootID, in.TaskID).Scan(&current); err != nil {
		return ProjectInstructionChange{}, fmt.Errorf("project instruction: load task version: %w", err)
	}
	next := current + 1
	state := ProjectInstructionStateObserved
	if in.Source == ProjectInstructionSourceUserMessage {
		state = ProjectInstructionStatePending
	}
	now := formatProjectTime(in.At)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_task_versions (root_id, task_id, version, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT(root_id, task_id) DO UPDATE SET version=excluded.version, updated_at=excluded.updated_at`,
		in.RootID, in.TaskID, next, now); err != nil {
		return ProjectInstructionChange{}, fmt.Errorf("project instruction: advance version: %w", err)
	}
	if state == ProjectInstructionStatePending {
		if _, err := tx.ExecContext(ctx, `
UPDATE project_instruction_changes
SET state=?, superseded_by=?, updated_at=?
WHERE root_id=? AND task_id=? AND source=? AND state=? AND seq < ?`,
			ProjectInstructionStateSuperseded, next, now, in.RootID, in.TaskID,
			ProjectInstructionSourceUserMessage, ProjectInstructionStatePending, next); err != nil {
			return ProjectInstructionChange{}, fmt.Errorf("project instruction: supersede older: %w", err)
		}
	}
	bodyHash := projectInstructionBodyHash(in.Body)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_instruction_changes (
  root_id, task_id, seq, message_id, idempotency_key, source, body, body_hash,
  state, superseded_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		in.RootID, in.TaskID, next, in.MessageID, in.IdempotencyKey, in.Source,
		in.Body, bodyHash, state, now, now); err != nil {
		return ProjectInstructionChange{}, fmt.Errorf("project instruction: insert change: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectInstructionChange{}, fmt.Errorf("project instruction: commit: %w", err)
	}
	return ProjectInstructionChange{
		RootID: in.RootID, TaskID: in.TaskID, Seq: next, MessageID: in.MessageID,
		IdempotencyKey: in.IdempotencyKey, Source: in.Source, Body: in.Body,
		BodyHash: bodyHash, State: state, CreatedAt: in.At, UpdatedAt: in.At,
	}, nil
}

func loadProjectInstructionByKey(ctx context.Context, tx *sql.Tx, rootID, taskID, key string) (ProjectInstructionChange, bool, error) {
	row := tx.QueryRowContext(ctx, `
SELECT root_id, task_id, seq, message_id, idempotency_key, source, body, body_hash,
       state, superseded_by, created_at, updated_at
FROM project_instruction_changes
WHERE root_id=? AND task_id=? AND idempotency_key=?`, rootID, taskID, key)
	change, err := scanProjectInstructionChange(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectInstructionChange{}, false, nil
	}
	if err != nil {
		return ProjectInstructionChange{}, false, fmt.Errorf("project instruction: load by key: %w", err)
	}
	return change, true, nil
}

type projectInstructionScanner interface {
	Scan(dest ...any) error
}

func scanProjectInstructionChange(scan projectInstructionScanner) (ProjectInstructionChange, error) {
	var c ProjectInstructionChange
	var createdRaw, updatedRaw string
	if err := scan.Scan(&c.RootID, &c.TaskID, &c.Seq, &c.MessageID, &c.IdempotencyKey,
		&c.Source, &c.Body, &c.BodyHash, &c.State, &c.SupersededBy,
		&createdRaw, &updatedRaw); err != nil {
		return ProjectInstructionChange{}, err
	}
	c.CreatedAt = parseProjectTime(createdRaw)
	c.UpdatedAt = parseProjectTime(updatedRaw)
	return c, nil
}

// RecordSessionOperation 是普通会话操作推进任务版本的入口：语义上不是新的
// 未解释用户要求，不阻塞 Router 既有动作，但会让此前按旧版本准备的动作失效。
func (s *ProjectInstructionStore) RecordSessionOperation(ctx context.Context, rootID, taskID, operationID, body string) (ProjectInstructionChange, error) {
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return ProjectInstructionChange{}, fmt.Errorf("%w: operation id required", ErrProjectInstructionInvalid)
	}
	if strings.TrimSpace(body) == "" {
		body = "session operation " + operationID
	}
	return s.RecordChange(ctx, ProjectInstructionInput{
		RootID: rootID, TaskID: taskID, MessageID: operationID,
		IdempotencyKey: "sessionop:" + operationID,
		Source:         ProjectInstructionSourceSessionOp, Body: body, At: time.Now().UTC(),
	})
}

func (s *ProjectInstructionStore) TaskVersion(ctx context.Context, rootID, taskID string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("project instruction: store not initialized")
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return 0, err
	}
	var version int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT version FROM project_task_versions WHERE root_id=? AND task_id=?), 0)`,
		strings.TrimSpace(rootID), strings.TrimSpace(taskID)).Scan(&version); err != nil {
		return 0, fmt.Errorf("project instruction: load task version: %w", err)
	}
	return version, nil
}

func (s *ProjectInstructionStore) ListChanges(ctx context.Context, rootID, taskID string) ([]ProjectInstructionChange, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("project instruction: store not initialized")
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT root_id, task_id, seq, message_id, idempotency_key, source, body, body_hash,
       state, superseded_by, created_at, updated_at
FROM project_instruction_changes
WHERE root_id=? AND task_id=? ORDER BY seq ASC`, rootID, taskID)
	if err != nil {
		return nil, fmt.Errorf("project instruction: list changes: %w", err)
	}
	defer rows.Close()
	out := []ProjectInstructionChange{}
	for rows.Next() {
		c, err := scanProjectInstructionChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// LatestPendingRequirement 返回最新的、尚未被 Router 决策解释的用户要求。
func (s *ProjectInstructionStore) LatestPendingRequirement(ctx context.Context, rootID, taskID string) (ProjectInstructionChange, bool, error) {
	if s == nil || s.db == nil {
		return ProjectInstructionChange{}, false, errors.New("project instruction: store not initialized")
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return ProjectInstructionChange{}, false, err
	}
	row := s.db.QueryRowContext(ctx, `
SELECT root_id, task_id, seq, message_id, idempotency_key, source, body, body_hash,
       state, superseded_by, created_at, updated_at
FROM project_instruction_changes
WHERE root_id=? AND task_id=? AND source=? AND state=?
ORDER BY seq DESC LIMIT 1`, rootID, taskID, ProjectInstructionSourceUserMessage, ProjectInstructionStatePending)
	c, err := scanProjectInstructionChange(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectInstructionChange{}, false, nil
	}
	if err != nil {
		return ProjectInstructionChange{}, false, fmt.Errorf("project instruction: latest pending: %w", err)
	}
	return c, true, nil
}

func (s *ProjectInstructionStore) MarkExplained(ctx context.Context, rootID, taskID string, seq int64) error {
	if s == nil || s.db == nil {
		return errors.New("project instruction: store not initialized")
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
UPDATE project_instruction_changes SET state=?, updated_at=?
WHERE root_id=? AND task_id=? AND seq=? AND state=?`,
		ProjectInstructionStateExplained, formatProjectTime(time.Now().UTC()),
		rootID, taskID, seq, ProjectInstructionStatePending); err != nil {
		return fmt.Errorf("project instruction: mark explained: %w", err)
	}
	return nil
}

// ReconcileJudged 把已经存在对应 Router 决策的 pending 要求标为 explained。
// 决策 TurnID 约定为 msg:<message_id>；trigger_ref 也可直接是 message_id。
func (s *ProjectInstructionStore) ReconcileJudged(ctx context.Context, rootID, taskID string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("project instruction: store not initialized")
	}
	if err := ensureProjectInstructionSchema(ctx, s.db); err != nil {
		return 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT seq, message_id FROM project_instruction_changes
WHERE root_id=? AND task_id=? AND source=? AND state=? ORDER BY seq ASC`,
		rootID, taskID, ProjectInstructionSourceUserMessage, ProjectInstructionStatePending)
	if err != nil {
		return 0, fmt.Errorf("project instruction: list pending for reconcile: %w", err)
	}
	var pending []ProjectInstructionChange
	for rows.Next() {
		var c ProjectInstructionChange
		if err := rows.Scan(&c.Seq, &c.MessageID); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	var explained int64
	for _, c := range pending {
		if strings.TrimSpace(c.MessageID) == "" {
			continue
		}
		var exists int
		if err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM router_decisions
WHERE task_id=? AND (turn_id=? OR trigger_ref=?))`,
			taskID, "msg:"+c.MessageID, c.MessageID).Scan(&exists); err != nil {
			return explained, fmt.Errorf("project instruction: check decision: %w", err)
		}
		if exists == 0 {
			continue
		}
		if err := s.MarkExplained(ctx, rootID, taskID, c.Seq); err != nil {
			return explained, err
		}
		explained++
	}
	return explained, nil
}

// CheckConflictingAction 要求任何与任务指令冲突的动作在最新未解释用户要求
// 得到 Router 判读之前不得执行；本动作所属决策若是该要求的判读结果则放行。
func (s *ProjectInstructionStore) CheckConflictingAction(ctx context.Context, rootID, taskID, decisionID string) error {
	if _, err := s.ReconcileJudged(ctx, rootID, taskID); err != nil {
		return err
	}
	req, found, err := s.LatestPendingRequirement(ctx, rootID, taskID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	decisionID = strings.TrimSpace(decisionID)
	if decisionID != "" {
		var turnID, triggerRef string
		err := s.db.QueryRowContext(ctx,
			`SELECT turn_id, COALESCE(trigger_ref, '') FROM router_decisions WHERE id=? AND task_id=?`,
			decisionID, taskID).Scan(&turnID, &triggerRef)
		if err == nil && (turnID == "msg:"+req.MessageID || triggerRef == req.MessageID) {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("project instruction: load decision for conflict check: %w", err)
		}
	}
	return fmt.Errorf("%w: seq=%d message=%s awaits router judgement",
		ErrProjectInstructionConflict, req.Seq, req.MessageID)
}
