package kanban

// Project Router 3b 打断/投递动作账本与目标核对（G-WTQ）。
//
// 决定号 + 动作序号是幂等键：先持久化准备记录，再核对版本、绑定代次与实际
// 回合；限时打断、等待结算后复核投递。未知外部效果落 unknown，重放只查证，
// 绝不换新请求号重试。持久 turn_id 与进程内代次分开记录。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ProjectInterruptStatePrepared           = "prepared"
	ProjectInterruptStateExecuting          = "executing"
	ProjectInterruptStateInterrupting       = "interrupting"
	ProjectInterruptStateAwaitingSettlement = "awaiting_settlement"
	ProjectInterruptStateDelivering         = "delivering"
	ProjectInterruptStateDelivered          = "delivered"
	ProjectInterruptStateSettledNoop        = "settled_noop"
	ProjectInterruptStateStale              = "stale"
	ProjectInterruptStateUnknown            = "unknown"
	ProjectInterruptStateFailed             = "failed"
)

var (
	ErrProjectInterruptConflict       = ErrProjectInstructionConflict
	ErrProjectInterruptStale          = errors.New("project interrupt: expected task/project version no longer current")
	ErrProjectInterruptBindingChanged = errors.New("project interrupt: target binding generation changed")
	ErrProjectInterruptUnknown        = errors.New("project interrupt: prior interrupt effect unknown; reconcile before retry")
)

var (
	projectInterruptInterruptTimeout = 2 * time.Second
	projectInterruptSettleTimeout    = 2 * time.Second
	projectInterruptPollInterval     = 5 * time.Millisecond
	projectInterruptProcessSeq       int64
)

// ProjectActiveTurnInspector 是 API 层进程内活动回合注册表的最小端口：返回
// 当前活动回合的进程内代次令牌与它持有的 turn_id。持久 turn_id 仍以
// router_events 的 turn_settled 为准；两者分开记录，不用一个替代另一个。
type ProjectActiveTurnInspector interface {
	ActiveProjectTurn(rootID, taskID, sessionKey string) (token uint64, turnID string, active bool)
}

type ProjectActiveTurnInspectorFunc func(rootID, taskID, sessionKey string) (token uint64, turnID string, active bool)

func (f ProjectActiveTurnInspectorFunc) ActiveProjectTurn(rootID, taskID, sessionKey string) (uint64, string, bool) {
	return f(rootID, taskID, sessionKey)
}

// 端口注册放在进程内注册表，不改共享 Service 结构体；主控接线时可移到字段。
var projectActiveTurnInspectors sync.Map // *sql.DB -> ProjectActiveTurnInspector

func (s *Service) SetProjectActiveTurnInspector(rootID string, inspector ProjectActiveTurnInspector) {
	if s == nil {
		return
	}
	store, err := s.taskStore(rootID)
	if err != nil || store == nil || store.db == nil {
		return
	}
	if inspector == nil {
		projectActiveTurnInspectors.Delete(store.db)
		return
	}
	projectActiveTurnInspectors.Store(store.db, inspector)
}

func projectActiveTurnInspectorFor(db *sql.DB) ProjectActiveTurnInspector {
	if db == nil {
		return nil
	}
	value, ok := projectActiveTurnInspectors.Load(db)
	if !ok || value == nil {
		return nil
	}
	inspector, _ := value.(ProjectActiveTurnInspector)
	return inspector
}

type ProjectInterruptAction struct {
	RootID                 string
	TaskID                 string
	DecisionID             string
	ActionSeq              int
	ActionKind             string
	BodyHash               string
	NodeID                 string
	RunflowNodeID          string
	SessionKey             string
	BindingVersion         int64
	ExecutionGen           int64
	InstructionSeq         int64
	TaskVersion            int64
	ProjectDecisionVersion int64
	PriorTurnID            string
	ProcessGeneration      int64
	ActiveTurnToken        string
	ActiveTurnID           string
	DurableTurnID          string
	State                  string
	ResultMessage          string
	ErrorCode              string
	ErrorText              string
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type ProjectInterruptStore struct {
	db *sql.DB
}

func NewProjectInterruptStore(db *sql.DB) *ProjectInterruptStore {
	return &ProjectInterruptStore{db: db}
}

func (s *TaskStore) ProjectInterrupts() *ProjectInterruptStore {
	if s == nil {
		return &ProjectInterruptStore{}
	}
	return NewProjectInterruptStore(s.db)
}

func projectInterruptBodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func nextProjectInterruptGeneration() int64 {
	return atomic.AddInt64(&projectInterruptProcessSeq, 1)
}

const projectInterruptColumns = `root_id, task_id, decision_id, action_seq, action_kind,
body_hash, node_id, runflow_node_id, session_key, binding_version, execution_gen,
instruction_seq, task_version, project_decision_version, prior_turn_id,
process_generation, active_turn_token, active_turn_id, durable_turn_id, state,
result_message, error_code, error_text, created_at, updated_at`

func (s *ProjectInterruptStore) args(a ProjectInterruptAction) []any {
	return []any{a.RootID, a.TaskID, a.DecisionID, a.ActionSeq, a.ActionKind,
		a.BodyHash, a.NodeID, a.RunflowNodeID, a.SessionKey, a.BindingVersion, a.ExecutionGen,
		a.InstructionSeq, a.TaskVersion, a.ProjectDecisionVersion, a.PriorTurnID,
		a.ProcessGeneration, a.ActiveTurnToken, a.ActiveTurnID, a.DurableTurnID, a.State,
		a.ResultMessage, a.ErrorCode, a.ErrorText, formatProjectTime(a.CreatedAt), formatProjectTime(a.UpdatedAt)}
}

func scanProjectInterruptAction(scan projectInstructionScanner) (ProjectInterruptAction, error) {
	var a ProjectInterruptAction
	var createdRaw, updatedRaw string
	if err := scan.Scan(&a.RootID, &a.TaskID, &a.DecisionID, &a.ActionSeq, &a.ActionKind,
		&a.BodyHash, &a.NodeID, &a.RunflowNodeID, &a.SessionKey, &a.BindingVersion, &a.ExecutionGen,
		&a.InstructionSeq, &a.TaskVersion, &a.ProjectDecisionVersion, &a.PriorTurnID,
		&a.ProcessGeneration, &a.ActiveTurnToken, &a.ActiveTurnID, &a.DurableTurnID, &a.State,
		&a.ResultMessage, &a.ErrorCode, &a.ErrorText, &createdRaw, &updatedRaw); err != nil {
		return ProjectInterruptAction{}, err
	}
	a.CreatedAt = parseProjectTime(createdRaw)
	a.UpdatedAt = parseProjectTime(updatedRaw)
	return a, nil
}

func (s *ProjectInterruptStore) Get(ctx context.Context, rootID, taskID, decisionID string, seq int) (ProjectInterruptAction, bool, error) {
	if s == nil || s.db == nil {
		return ProjectInterruptAction{}, false, errors.New("project interrupt: store not initialized")
	}
	if err := ensureProjectInterruptSchema(ctx, s.db); err != nil {
		return ProjectInterruptAction{}, false, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+projectInterruptColumns+`
FROM project_interrupt_actions WHERE root_id=? AND task_id=? AND decision_id=? AND action_seq=?`,
		strings.TrimSpace(rootID), strings.TrimSpace(taskID), strings.TrimSpace(decisionID), seq)
	a, err := scanProjectInterruptAction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectInterruptAction{}, false, nil
	}
	if err != nil {
		return ProjectInterruptAction{}, false, fmt.Errorf("project interrupt: load action: %w", err)
	}
	return a, true, nil
}

func (s *ProjectInterruptStore) RecordPrepared(ctx context.Context, a ProjectInterruptAction) error {
	if s == nil || s.db == nil {
		return errors.New("project interrupt: store not initialized")
	}
	if err := ensureProjectInterruptSchema(ctx, s.db); err != nil {
		return err
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.CreatedAt
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(strings.Split(projectInterruptColumns, ","))), ", ")
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_interrupt_actions (`+projectInterruptColumns+`)
VALUES (`+placeholders+`) ON CONFLICT(root_id, task_id, decision_id, action_seq) DO NOTHING`, s.args(a)...)
	if err != nil {
		return fmt.Errorf("project interrupt: insert prepared: %w", err)
	}
	return nil
}

func (s *ProjectInterruptStore) Update(ctx context.Context, a ProjectInterruptAction) error {
	if s == nil || s.db == nil {
		return errors.New("project interrupt: store not initialized")
	}
	if err := ensureProjectInterruptSchema(ctx, s.db); err != nil {
		return err
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = time.Now().UTC()
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(strings.Split(projectInterruptColumns, ","))), ", ")
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_interrupt_actions (`+projectInterruptColumns+`)
VALUES (`+placeholders+`) ON CONFLICT(root_id, task_id, decision_id, action_seq) DO UPDATE SET
action_kind=excluded.action_kind, body_hash=excluded.body_hash, node_id=excluded.node_id,
runflow_node_id=excluded.runflow_node_id, session_key=excluded.session_key,
binding_version=excluded.binding_version, execution_gen=excluded.execution_gen,
instruction_seq=excluded.instruction_seq, task_version=excluded.task_version,
project_decision_version=excluded.project_decision_version, prior_turn_id=excluded.prior_turn_id,
process_generation=excluded.process_generation, active_turn_token=excluded.active_turn_token,
active_turn_id=excluded.active_turn_id, durable_turn_id=excluded.durable_turn_id,
state=excluded.state, result_message=excluded.result_message, error_code=excluded.error_code,
error_text=excluded.error_text, updated_at=excluded.updated_at`, s.args(a)...)
	if err != nil {
		return fmt.Errorf("project interrupt: update action: %w", err)
	}
	return nil
}

func projectInterruptErrorForRecord(a ProjectInterruptAction) error {
	switch a.ErrorCode {
	case "binding_changed":
		return fmt.Errorf("%w: %s", ErrProjectInterruptBindingChanged, a.ErrorText)
	case "unknown":
		return fmt.Errorf("%w: %s", ErrProjectInterruptUnknown, a.ErrorText)
	case "stale_version":
		return fmt.Errorf("%w: %s", ErrProjectInterruptStale, a.ErrorText)
	case "conflict":
		return fmt.Errorf("%w: %s", ErrProjectInterruptConflict, a.ErrorText)
	default:
		return fmt.Errorf("project interrupt: action %s/%d ended in %s: %s",
			a.DecisionID, a.ActionSeq, a.State, a.ErrorText)
	}
}

// 已开始的副作用只查证，不能因进程退出或超时而再次打断、唤醒或重试节点。
func (s *ActivityService) resumeInterrupt(ctx context.Context, pi *ProjectInterruptStore, rec *ProjectInterruptAction) (projectInterruptOutcome, bool, error) {
	switch rec.State {
	case ProjectInterruptStatePrepared:
		return projectInterruptOutcome{}, false, nil
	case ProjectInterruptStateDelivered:
		return projectInterruptOutcome{Interrupted: rec.ResultMessage == "interrupted", Delivered: rec.ResultMessage == "queued"}, true, nil
	case ProjectInterruptStateSettledNoop:
		return projectInterruptOutcome{}, true, nil
	case ProjectInterruptStateInterrupting, ProjectInterruptStateAwaitingSettlement, ProjectInterruptStateUnknown, ProjectInterruptStateDelivering:
		if out, ok, err := s.reconcileUnknownInterrupt(ctx, pi, rec); err != nil || ok {
			return out, true, err
		}
		if rec.State != ProjectInterruptStateDelivering {
			settled, ok, err := s.unknownInterruptSettlement(ctx, rec)
			if err != nil {
				return projectInterruptOutcome{}, true, err
			}
			if ok {
				rec.DurableTurnID = settled.turnID
				return projectInterruptOutcome{}, false, nil
			}
		}
		return projectInterruptOutcome{}, true, ErrProjectInterruptUnknown
	case ProjectInterruptStateFailed, ProjectInterruptStateStale:
		return projectInterruptOutcome{}, true, projectInterruptErrorForRecord(*rec)
	default:
		return projectInterruptOutcome{}, true, ErrProjectInterruptUnknown
	}
}

// 只有一个调用方能从读到的状态进入执行。崩溃遗留的执行记录须先核对外部效果。
func (s *ProjectInterruptStore) claim(ctx context.Context, a ProjectInterruptAction) error {
	res, err := s.db.ExecContext(ctx, `UPDATE project_interrupt_actions SET state=?
WHERE root_id=? AND task_id=? AND decision_id=? AND action_seq=? AND state=? AND process_generation=?
AND action_kind=? AND body_hash=? AND runflow_node_id=?`,
		ProjectInterruptStateExecuting, a.RootID, a.TaskID, a.DecisionID, a.ActionSeq, a.State, a.ProcessGeneration, a.ActionKind, a.BodyHash, a.RunflowNodeID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrProjectInterruptUnknown
	}
	return nil
}
