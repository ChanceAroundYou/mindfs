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

	agenttypes "mindfs/server/internal/agent/types"
)

// StopScopeKind 区分五类停止边界：它们撤销的范围、是否改任务状态、以及
// 能否保留资源事实都不同，不能用一个「取消」布尔混在一起。
type StopScopeKind string

const (
	// StopScopeInterrupt 只打断当前在途回合，节点仍是 running。
	StopScopeInterrupt StopScopeKind = "interrupt"
	// StopScopeCancelNode 取消一个节点，下游收敛，任务保持非终态。
	StopScopeCancelNode StopScopeKind = "cancel_node"
	// StopScopeStopRun 停止当前轮，任务回到 pending，旧身份与投递被撤销。
	StopScopeStopRun StopScopeKind = "stop_run"
	// StopScopeCancelTask 取消任务，进入 cancelled 终态并封死旧身份。
	StopScopeCancelTask StopScopeKind = "cancel_task"
	// StopScopeExternalJob 控制外部作业；未确认时保留资源占用与事实。
	StopScopeExternalJob StopScopeKind = "external_job"
)

const (
	StopScopeKindInterrupt   = StopScopeInterrupt
	StopScopeKindCancelNode  = StopScopeCancelNode
	StopScopeKindStopRun     = StopScopeStopRun
	StopScopeKindCancelTask  = StopScopeCancelTask
	StopScopeKindExternalJob = StopScopeExternalJob
)

const (
	stopScopeKindTerminal = "terminal"

	StopScopeStateSealed       = "sealed"
	StopScopeStateConfirmed    = "confirmed"
	StopScopeStateReauthorized = "reauthorized"
	StopScopeStateFailed       = "failed"
)

var (
	ErrStopScopeNotFound = errors.New("stop scope not found")
	ErrStopScopeSealed   = errors.New("stop scope sealed")
	ErrStopScopeInvalid  = errors.New("stop scope invalid")
)

// StopScopeRequest 描述一次停止动作。ScopeID 是幂等键：同一 ScopeID 重放
// 只返回已落库结果，不重复打断/撤权/调用外部作业控制器。
type StopScopeRequest struct {
	ScopeID       string
	Kind          StopScopeKind
	RootID        string
	TaskID        string
	RunID         string
	RunflowNodeID string
	NodeRunID     string // 与 RunflowNodeID 同义（节点 attempt 行 id）
	SessionKey    string
	ExecutionGen  int64
	ExternalJobID string
	Reason        string
	Actor         string
}

// StopScope 是持久化的停止范围。Terminal 标记终态封板，只有显式 Reopen
// （terminal→pending）才会把它置为 reauthorized。
type StopScope struct {
	ScopeID        string    `json:"scope_id"`
	RootID         string    `json:"root_id"`
	TaskID         string    `json:"task_id"`
	RunID          string    `json:"run_id,omitempty"`
	RunflowNodeID  string    `json:"runflow_node_id,omitempty"`
	ExecutionGen   int64     `json:"execution_gen,omitempty"`
	SessionKey     string    `json:"session_key,omitempty"`
	ExternalJobID  string    `json:"external_job_id,omitempty"`
	Kind           string    `json:"kind"`
	State          string    `json:"state"`
	Terminal       bool      `json:"terminal"`
	TerminalStatus string    `json:"terminal_status,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Actor          string    `json:"actor,omitempty"`
	ResultJSON     string    `json:"result_json,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	ConfirmedAt    time.Time `json:"confirmed_at,omitempty"`
}

// StopScopeWorkerRevocation 是一次 Worker 身份撤权的可审计结果。未隔离
// （仍有 writer lease）时由调用方保留为未确认资源，不假装撤权完成。
type StopScopeWorkerRevocation struct {
	DelegationID   string `json:"delegation_id"`
	Actor          string `json:"actor"`
	State          string `json:"state"`
	Revoked        bool   `json:"revoked"`
	RevokedLeases  int    `json:"revoked_leases"`
	PendingWriters int    `json:"pending_writers"`
	Isolated       bool   `json:"isolated"`
	Fact           string `json:"fact,omitempty"`
}

// StopScopeInFlightFact 记录封板时观察到的在途节点和核实的终态。
type StopScopeInFlightFact struct {
	RunflowNodeID string `json:"runflow_node_id"`
	NodeID        string `json:"node_id"`
	Action        string `json:"action"`
	BeforeStatus  string `json:"before_status"`
	AfterStatus   string `json:"after_status"`
	Confirmed     bool   `json:"confirmed"`
	Fact          string `json:"fact,omitempty"`
}

// StopScopeResult 是 ApplyStopScope / StopScopeStatus 的统一回执。
type StopScopeResult struct {
	Scope                StopScope                   `json:"scope"`
	Confirmed            bool                        `json:"confirmed"`
	RevokedInbox         int                         `json:"revoked_inbox"`
	CancelledWaits       int                         `json:"cancelled_waits"`
	BlockedComments      int                         `json:"blocked_comments"`
	BlockedMessages      int                         `json:"blocked_messages"`
	WorkerRevocations    []StopScopeWorkerRevocation `json:"worker_revocations,omitempty"`
	InFlightFacts        []StopScopeInFlightFact     `json:"in_flight_facts,omitempty"`
	UnconfirmedResources []string                    `json:"unconfirmed_resources,omitempty"`
	Facts                []string                    `json:"facts,omitempty"`
}

// StopScopeControl 是留给 Router/3d 的最小控制接口。具体动作与现有
// Cancel/Pause/Complete 入口并存，不改真实准入。
type StopScopeControl interface {
	ApplyStopScope(ctx context.Context, req StopScopeRequest) (StopScopeResult, error)
	StopScopeStatus(ctx context.Context, rootID, scopeID string) (StopScopeResult, error)
}

var _ StopScopeControl = (*Service)(nil)

// StopScopeWorkerRevoker 与 1d 的 *agent.Pool.RevokeWorker 方法集一致，
// 装配层直接注入 Pool 即可，不需要 kanban 反向依赖 agent 包。
type StopScopeWorkerRevoker interface {
	RevokeWorker(delegationID, actor string) (agenttypes.WorkerRevocation, error)
}

// StopScopeExternalJobRecord 是外部计算/作业的资源事实。停止请求未确认时
// ResourceHeld 保持 true、Confirmed=false，管理动作不重新启动它。
type StopScopeExternalJobRecord struct {
	JobID              string    `json:"job_id"`
	RootID             string    `json:"root_id"`
	TaskID             string    `json:"task_id"`
	RunID              string    `json:"run_id,omitempty"`
	RunflowNodeID      string    `json:"runflow_node_id,omitempty"`
	WorkerDelegationID string    `json:"worker_delegation_id,omitempty"`
	Resource           string    `json:"resource,omitempty"`
	State              string    `json:"state"`
	Fact               string    `json:"fact,omitempty"`
	RequestID          string    `json:"request_id,omitempty"`
	StopScopeID        string    `json:"stop_scope_id,omitempty"`
	StopReason         string    `json:"stop_reason,omitempty"`
	ResourceHeld       bool      `json:"resource_held"`
	Confirmed          bool      `json:"confirmed"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// StopScopeExternalStop 是传给外部作业控制器的停止请求。
type StopScopeExternalStop struct {
	ScopeID            string `json:"scope_id"`
	RootID             string `json:"root_id"`
	TaskID             string `json:"task_id"`
	RunID              string `json:"run_id,omitempty"`
	RunflowNodeID      string `json:"runflow_node_id,omitempty"`
	JobID              string `json:"job_id"`
	WorkerDelegationID string `json:"worker_delegation_id,omitempty"`
	Resource           string `json:"resource,omitempty"`
	Reason             string `json:"reason,omitempty"`
	Actor              string `json:"actor,omitempty"`
}

// StopScopeExternalController 返回 (confirmed, fact, err)；只有 confirmed=true
// 才允许释放资源占用。err 或 confirmed=false 都按未确认保留事实与资源。
type StopScopeExternalController interface {
	StopExternalJob(ctx context.Context, req StopScopeExternalStop) (bool, string, error)
}

type stopScopePortSet struct {
	mu       sync.RWMutex
	revokers map[*sql.DB]StopScopeWorkerRevoker
	extCtrl  map[*sql.DB]StopScopeExternalController
}

var stopScopePorts = stopScopePortSet{
	revokers: map[*sql.DB]StopScopeWorkerRevoker{},
	extCtrl:  map[*sql.DB]StopScopeExternalController{},
}

func (p *stopScopePortSet) setRevoker(db *sql.DB, r StopScopeWorkerRevoker) {
	if db == nil {
		return
	}
	p.mu.Lock()
	if r == nil {
		delete(p.revokers, db)
	} else {
		p.revokers[db] = r
	}
	p.mu.Unlock()
}

func (p *stopScopePortSet) revoker(db *sql.DB) StopScopeWorkerRevoker {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.revokers[db]
}

func (p *stopScopePortSet) setExternal(db *sql.DB, c StopScopeExternalController) {
	if db == nil {
		return
	}
	p.mu.Lock()
	if c == nil {
		delete(p.extCtrl, db)
	} else {
		p.extCtrl[db] = c
	}
	p.mu.Unlock()
}

func (p *stopScopePortSet) external(db *sql.DB) StopScopeExternalController {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.extCtrl[db]
}

// SetStopScopeWorkerRevoker 绑定该 root 的 Worker 撤权端口（通常传 *agent.Pool）。
func (s *Service) SetStopScopeWorkerRevoker(rootID string, revoker StopScopeWorkerRevoker) {
	store, err := s.taskStore(rootID)
	if err != nil || store == nil {
		return
	}
	stopScopePorts.setRevoker(store.db, revoker)
}

// SetStopScopeExternalController 绑定该 root 的外部作业停止端口。
func (s *Service) SetStopScopeExternalController(rootID string, c StopScopeExternalController) {
	store, err := s.taskStore(rootID)
	if err != nil || store == nil {
		return
	}
	stopScopePorts.setExternal(store.db, c)
}

func normalizeStopScopeRequest(req StopScopeRequest) (StopScopeRequest, error) {
	req.ScopeID = strings.TrimSpace(req.ScopeID)
	if req.ScopeID == "" {
		req.ScopeID = newID("scope")
	}
	req.Kind = StopScopeKind(strings.TrimSpace(string(req.Kind)))
	req.RootID = strings.TrimSpace(req.RootID)
	req.TaskID = strings.TrimSpace(req.TaskID)
	req.RunID = strings.TrimSpace(req.RunID)
	req.RunflowNodeID = strings.TrimSpace(req.RunflowNodeID)
	if req.RunflowNodeID == "" {
		req.RunflowNodeID = strings.TrimSpace(req.NodeRunID)
	}
	req.SessionKey = strings.TrimSpace(req.SessionKey)
	req.ExternalJobID = strings.TrimSpace(req.ExternalJobID)
	req.Reason = strings.TrimSpace(req.Reason)
	req.Actor = strings.TrimSpace(req.Actor)
	if req.Actor == "" {
		req.Actor = "operator"
	}
	switch req.Kind {
	case StopScopeInterrupt, StopScopeCancelNode, StopScopeStopRun, StopScopeCancelTask, StopScopeExternalJob:
	default:
		return req, fmt.Errorf("%w: unknown kind %q", ErrStopScopeInvalid, req.Kind)
	}
	if req.RootID == "" || req.TaskID == "" {
		return req, fmt.Errorf("%w: root_id and task_id required", ErrStopScopeInvalid)
	}
	if req.Kind == StopScopeExternalJob && req.ExternalJobID == "" {
		return req, fmt.Errorf("%w: external_job_id required", ErrStopScopeInvalid)
	}
	if req.Reason == "" {
		req.Reason = string(req.Kind)
	}
	return req, nil
}

// ApplyStopScope 先持久化调度闸，再执行撤销/撤权/外部停止并确认结果。
func (s *Service) ApplyStopScope(ctx context.Context, req StopScopeRequest) (StopScopeResult, error) {
	if s == nil {
		return StopScopeResult{}, errors.New("stop scope service required")
	}
	req, err := normalizeStopScopeRequest(req)
	if err != nil {
		return StopScopeResult{}, err
	}
	store, err := s.taskStore(req.RootID)
	if err != nil {
		return StopScopeResult{}, err
	}
	task, err := store.GetTask(ctx, req.TaskID)
	if err != nil {
		return StopScopeResult{}, err
	}
	req.RootID = task.RootID
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return StopScopeResult{}, err
	}
	// 先核实任务与运行归属，旧代次不能封住新节点或中断新回合。
	if req.RunflowNodeID != "" && (req.Kind == StopScopeInterrupt || req.Kind == StopScopeCancelNode) {
		run, node, err := s.resolveStopScopeNode(ctx, store, task.ID, req.RunID, req.RunflowNodeID)
		if err != nil {
			return StopScopeResult{}, err
		}
		if (req.ExecutionGen != 0 && req.ExecutionGen != node.ExecutionGen) ||
			(req.SessionKey != "" && req.SessionKey != node.SessionKey) {
			return StopScopeResult{}, fmt.Errorf("%w: node binding changed", ErrStopScopeInvalid)
		}
		req.RunID, req.RunflowNodeID = run.ID, node.ID
		req.ExecutionGen, req.SessionKey = node.ExecutionGen, node.SessionKey
	} else if req.RunID != "" && req.Kind != StopScopeExternalJob {
		if _, err := s.stopScopeRunForTask(ctx, store, task.ID, req.RunID); err != nil {
			return StopScopeResult{}, err
		}
	}
	if existing, loadErr := loadStopScope(ctx, store.db, req.ScopeID); loadErr == nil {
		if existing.RootID != req.RootID || existing.TaskID != req.TaskID || existing.Kind != string(req.Kind) ||
			existing.Actor != req.Actor || existing.ExternalJobID != req.ExternalJobID ||
			(req.RunID != "" && existing.RunID != req.RunID) ||
			(req.RunflowNodeID != "" && existing.RunflowNodeID != req.RunflowNodeID) ||
			(req.SessionKey != "" && existing.SessionKey != req.SessionKey) ||
			(req.ExecutionGen != 0 && existing.ExecutionGen != req.ExecutionGen) {
			return StopScopeResult{}, fmt.Errorf("%w: scope %s conflicts with existing request", ErrStopScopeInvalid, req.ScopeID)
		}
		if existing.State == StopScopeStateConfirmed || existing.State == StopScopeStateReauthorized {
			var out StopScopeResult
			if err := json.Unmarshal([]byte(existing.ResultJSON), &out); err != nil {
				out = StopScopeResult{Scope: existing, Confirmed: existing.ConfirmedAt.IsZero() == false}
			}
			out.Scope = existing
			return out, nil
		}
	} else if !errors.Is(loadErr, ErrStopScopeNotFound) {
		return StopScopeResult{}, loadErr
	}
	now := time.Now().UTC()
	scope := StopScope{
		ScopeID: req.ScopeID, RootID: req.RootID, TaskID: req.TaskID,
		RunID: req.RunID, RunflowNodeID: req.RunflowNodeID, ExecutionGen: req.ExecutionGen,
		SessionKey: req.SessionKey, ExternalJobID: req.ExternalJobID,
		Kind: string(req.Kind), State: StopScopeStateSealed,
		Reason: req.Reason, Actor: req.Actor, ResultJSON: "{}",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := writeStopScope(ctx, store.db, scope); err != nil {
		return StopScopeResult{}, err
	}
	res := StopScopeResult{Scope: scope, Confirmed: true}
	var actionErr error
	switch req.Kind {
	case StopScopeInterrupt:
		actionErr = s.applyInterruptScope(ctx, store, task, req, &res)
	case StopScopeCancelNode:
		actionErr = s.applyCancelNodeScope(ctx, store, task, req, &res)
	case StopScopeStopRun:
		actionErr = s.applyStopRunScope(ctx, store, task, req, &res)
	case StopScopeCancelTask:
		actionErr = s.applyCancelTaskScope(ctx, store, task, req, &res)
	case StopScopeExternalJob:
		actionErr = s.applyExternalJobScope(ctx, store, task, req, &res)
	}
	res.Confirmed = res.Confirmed && len(res.UnconfirmedResources) == 0 && actionErr == nil
	state := StopScopeStateSealed
	if actionErr != nil {
		state = StopScopeStateFailed
		res.Confirmed = false
	} else if res.Confirmed {
		state = StopScopeStateConfirmed
	}
	res.Scope.State = state
	res.Scope.UpdatedAt = time.Now().UTC()
	if state == StopScopeStateConfirmed {
		res.Scope.ConfirmedAt = res.Scope.UpdatedAt
	}
	raw, _ := json.Marshal(res)
	res.Scope.ResultJSON = string(raw)
	if err := writeStopScope(ctx, store.db, res.Scope); err != nil {
		return res, err
	}
	if actionErr != nil {
		return res, actionErr
	}
	return res, nil
}

// StopScopeStatus 读取已持久化停止范围。未找到时返回 ErrStopScopeNotFound。
func (s *Service) StopScopeStatus(ctx context.Context, rootID, scopeID string) (StopScopeResult, error) {
	if s == nil {
		return StopScopeResult{}, errors.New("stop scope service required")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return StopScopeResult{}, err
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return StopScopeResult{}, err
	}
	scope, err := loadStopScope(ctx, store.db, scopeID)
	if err != nil {
		return StopScopeResult{}, err
	}
	if scope.RootID != strings.TrimSpace(rootID) {
		return StopScopeResult{}, ErrStopScopeNotFound
	}
	var out StopScopeResult
	if strings.TrimSpace(scope.ResultJSON) != "" && scope.ResultJSON != "{}" {
		_ = json.Unmarshal([]byte(scope.ResultJSON), &out)
	}
	out.Scope = scope
	return out, nil
}
