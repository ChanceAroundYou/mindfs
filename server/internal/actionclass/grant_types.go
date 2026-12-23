package actionclass

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Project Router 1c 独立许可事务。
//
// 授权（Authorizer）回答「是否允许」；本引擎回答「这一次执行能否真正发生」。
// 目标端先登记 prepare 并锁住实际资源，控制端在同一 task 上按序提交或取消：
// 取消先到则零启动；许可先到则进入在途，不能被声称为已撤回。许可一次性、
// 绑定目标/执行实例/连接，不能跨断线复用，重启后无法确认的进程绝不二次启动。

type GrantState string

const (
	GrantPrepared  GrantState = "prepared"
	GrantGranted   GrantState = "granted"
	GrantInFlight  GrantState = "in_flight"
	GrantUnknown   GrantState = "unknown"
	GrantCancelled GrantState = "cancelled"
	GrantStopped   GrantState = "stopped"
	GrantCompleted GrantState = "completed"
)

var (
	ErrGrantNotFound        = errors.New("actionclass: grant record not found")
	ErrGrantCancelled       = errors.New("actionclass: grant cancelled or task stopped")
	ErrGrantResourceBusy    = errors.New("actionclass: resource already locked by another grant")
	ErrGrantStaleVersion    = errors.New("actionclass: decision version or mandate generation is stale")
	ErrGrantMandate         = errors.New("actionclass: effective mandate missing on commit")
	ErrGrantProhibited      = errors.New("actionclass: action prohibited by active stop on commit")
	ErrGrantApproval        = errors.New("actionclass: approval invalid or missing on commit")
	ErrGrantInvalidPermit   = errors.New("actionclass: execution permit invalid or unbound")
	ErrGrantConnection      = errors.New("actionclass: permit connection/instance/target mismatch")
	ErrGrantAlreadyIssued   = errors.New("actionclass: grant permit already issued once")
	ErrGrantAlreadyLaunched = errors.New("actionclass: action already launched or in flight")
	ErrGrantReplay          = errors.New("actionclass: one-shot permit replayed")
	ErrGrantPermitRevoked   = errors.New("actionclass: execution permit revoked")
	ErrGrantStopUnconfirmed = errors.New("actionclass: stop could not be confirmed")
	ErrGrantRecheck         = errors.New("actionclass: target recheck refused launch")
	ErrGrantSimulatedCrash  = errors.New("actionclass: simulated crash after process create")
)

type GrantRequest struct {
	ActionID          string   `json:"action_id"`
	TaskID            string   `json:"task_id"`
	ProjectID         string   `json:"project_id"`
	TargetNode        string   `json:"target_node"`
	RootID            string   `json:"root_id"`
	RootInstance      string   `json:"root_instance"`
	Revision          int64    `json:"revision,omitempty"`
	Action            string   `json:"action,omitempty"`
	Resource          string   `json:"resource"`
	ParamsDigest      string   `json:"params_digest"`
	ConnectionID      string   `json:"connection_id"`
	ExecutionInstance string   `json:"execution_instance"`
	MandateGeneration int64    `json:"mandate_generation"`
	DecisionVersion   int64    `json:"decision_version"`
	RequiresApproval  bool     `json:"requires_approval"`
	ActorID           string   `json:"actor_id,omitempty"`
	ActorRole         string   `json:"actor_role,omitempty"`
	SessionKey        string   `json:"session_key,omitempty"`
	MandateTaskID     string   `json:"mandate_task_id,omitempty"`
	Scopes            []string `json:"scopes,omitempty"`
}

type GrantDecision struct {
	DecisionVersion   int64  `json:"decision_version"`
	MandateGeneration int64  `json:"mandate_generation"`
	MandateValid      bool   `json:"mandate_valid"`
	Prohibited        bool   `json:"prohibited"`
	ApprovalValid     bool   `json:"approval_valid"`
	TargetNode        string `json:"target_node"`
	ExecutionInstance string `json:"execution_instance"`
	ConnectionID      string `json:"connection_id"`
}

type ExecutionPermit struct {
	PermitID          string `json:"permit_id"`
	ActionID          string `json:"action_id"`
	TargetNode        string `json:"target_node"`
	ExecutionInstance string `json:"execution_instance"`
	ConnectionID      string `json:"connection_id"`
	MandateGeneration int64  `json:"mandate_generation"`
	DecisionVersion   int64  `json:"decision_version"`
	Granted           bool   `json:"granted"`
	Revoked           bool   `json:"revoked"`
}

type StopReceipt struct {
	ActionID   string    `json:"action_id"`
	TaskID     string    `json:"task_id"`
	TargetNode string    `json:"target_node"`
	Resource   string    `json:"resource"`
	Reason     string    `json:"reason"`
	Confirmed  bool      `json:"confirmed"`
	At         time.Time `json:"at"`
}

type GrantRecord struct {
	ActionID          string           `json:"action_id"`
	TaskID            string           `json:"task_id"`
	ProjectID         string           `json:"project_id"`
	TargetNode        string           `json:"target_node"`
	RootID            string           `json:"root_id"`
	RootInstance      string           `json:"root_instance"`
	Revision          int64            `json:"revision,omitempty"`
	Action            string           `json:"action,omitempty"`
	Resource          string           `json:"resource"`
	ParamsDigest      string           `json:"params_digest"`
	ConnectionID      string           `json:"connection_id"`
	ExecutionInstance string           `json:"execution_instance"`
	MandateGeneration int64            `json:"mandate_generation"`
	DecisionVersion   int64            `json:"decision_version"`
	RequiresApproval  bool             `json:"requires_approval"`
	ActorID           string           `json:"actor_id,omitempty"`
	ActorRole         string           `json:"actor_role,omitempty"`
	SessionKey        string           `json:"session_key,omitempty"`
	MandateTaskID     string           `json:"mandate_task_id,omitempty"`
	Scopes            []string         `json:"scopes,omitempty"`
	State             GrantState       `json:"state"`
	Permit            *ExecutionPermit `json:"permit,omitempty"`
	LaunchAttempted   bool             `json:"launch_attempted"`
	LaunchCount       int              `json:"launch_count"`
	ProcessID         string           `json:"process_id,omitempty"`
	StopRequested     bool             `json:"stop_requested"`
	StopReceipt       *StopReceipt     `json:"stop_receipt,omitempty"`
	Reason            string           `json:"reason,omitempty"`
	UpdatedAt         time.Time        `json:"updated_at"`
}

type LaunchResult struct {
	ProcessID string `json:"process_id"`
	Started   bool   `json:"started"`
}

type ProcessState string

const (
	ProcessRunning ProcessState = "running"
	ProcessExited  ProcessState = "exited"
	ProcessGone    ProcessState = "gone"
	ProcessUnknown ProcessState = "unknown"
)

type Launcher interface {
	Launch(ctx context.Context, actionID string, req GrantRequest) (LaunchResult, error)
	Stop(ctx context.Context, actionID string) (bool, error)
	Probe(ctx context.Context, actionID string) (ProcessState, error)
}

type TargetConnection struct {
	ID         string `json:"id"`
	Instance   string `json:"instance"`
	TargetNode string `json:"target_node"`
	Connected  bool   `json:"connected"`
}

type GrantHooks struct {
	AfterPrepare       func(actionID string) error
	AfterGrant         func(actionID string) error
	AfterProcessCreate func(actionID string) error
}

type grantLedger struct {
	Version     int                     `json:"version"`
	Records     map[string]*GrantRecord `json:"records"`
	StoppedTask map[string]bool         `json:"stopped_tasks,omitempty"`
}

const grantLedgerFile = "grant_ledger.json"

type GrantEngine struct {
	mu      sync.Mutex
	dir     string
	records map[string]*GrantRecord
	stopped map[string]bool
	locks   map[string]string // resource -> action id
	hooks   GrantHooks
	now     func() time.Time
	seq     int64
}

func NewGrantEngineAt(dir string) (*GrantEngine, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("actionclass: grant dir required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("actionclass: create grant dir: %w", err)
	}
	engine := &GrantEngine{
		dir: dir, records: map[string]*GrantRecord{}, stopped: map[string]bool{},
		locks: map[string]string{}, now: func() time.Time { return time.Now().UTC() },
	}
	raw, err := os.ReadFile(filepath.Join(dir, grantLedgerFile))
	if err != nil {
		if os.IsNotExist(err) {
			return engine, nil
		}
		return nil, fmt.Errorf("actionclass: read grant ledger: %w", err)
	}
	var ledger grantLedger
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return nil, fmt.Errorf("actionclass: decode grant ledger: %w", err)
	}
	if ledger.Records == nil {
		ledger.Records = map[string]*GrantRecord{}
	}
	if ledger.StoppedTask == nil {
		ledger.StoppedTask = map[string]bool{}
	}
	engine.records = ledger.Records
	engine.stopped = ledger.StoppedTask
	engine.rebuildLocksLocked()
	return engine, nil
}

func (e *GrantEngine) SetHooks(hooks GrantHooks) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hooks = hooks
}

func (e *GrantEngine) rebuildLocksLocked() {
	e.locks = map[string]string{}
	for id, rec := range e.records {
		if rec.Resource == "" || !grantHoldsResource(rec.State) {
			continue
		}
		e.locks[rec.Resource] = id
	}
}

func grantHoldsResource(state GrantState) bool {
	switch state {
	case GrantPrepared, GrantGranted, GrantInFlight, GrantUnknown:
		return true
	default:
		return false
	}
}

func cloneGrantRecord(rec *GrantRecord) GrantRecord {
	if rec == nil {
		return GrantRecord{}
	}
	out := *rec
	if rec.Permit != nil {
		permit := *rec.Permit
		out.Permit = &permit
	}
	if rec.StopReceipt != nil {
		receipt := *rec.StopReceipt
		out.StopReceipt = &receipt
	}
	out.Scopes = append([]string(nil), rec.Scopes...)
	return out
}

func (e *GrantEngine) persistLocked() error {
	ledger := grantLedger{Version: 1, Records: e.records, StoppedTask: e.stopped}
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(e.dir, ".grant-ledger-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, filepath.Join(e.dir, grantLedgerFile)); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (e *GrantEngine) Record(actionID string) (GrantRecord, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, ok := e.records[actionID]
	if !ok {
		return GrantRecord{}, false
	}
	return cloneGrantRecord(rec), true
}

func (e *GrantEngine) Snapshot() []GrantRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	ids := make([]string, 0, len(e.records))
	for id := range e.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]GrantRecord, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneGrantRecord(e.records[id]))
	}
	return out
}
