package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Project Router 3b/4b 独立单动作提交接口（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 这是供后续项目工具在长回合中立即调用的隔离接口：不接旧 Router 收集器，也不接
// 生产装配。它复用 ProjectRecoveryStore 的持久责任账本与按动作认领，不另建队列。
// 动作号只由稳定决定身份（root/project/context/决定号）加动作序号派生；同号但
// 冻结图、目标任务或预期版本不同一律冲突，完成后的同号回放返回原结果。
//
// 外部执行端由适配器注入（测试用假执行端）：Execute 产生副作用，Lookup 只按
// 动作号查询实际 Run ID 与处理证据。授权、依赖与撤销检查必须由调用方提供
// 三项回调，并在任何副作用前复核；缺失即拒绝。recorded 只表示意图已登记，
// 不等于已启动；外部查证未知时返回错误，不盲目重派。
//
// 主控后续接线签名（本批不装配到生产）：
//
//	submitter := kanban.NewProjectActionSubmitter(taskStore, executorAdapter)
//	res, err := submitter.Submit(ctx, kanban.ProjectActionSubmitRequest{
//		RootID: root.ID, ProjectID: projectID, ContextKey: contextKey,
//		DecisionID: decision.ID, ActionSeq: seq, TaskID: taskID,
//		GraphDigest: frozenGraphDigest, ExpectedVersion: version,
//		BindingGeneration: bindingGen,
//	}, kanban.ProjectActionSubmitOptions{Gate: gate, Claimer: "router-turn:<id>"})
//	inspected, err := submitter.Inspect(ctx, actionID) // 只读对账，无副作用
//
// 未覆盖条件（交主控接线时处理）：未接生产/旧收集器与真实工具注册；未读取当前
// 项目决定版本/绑定代次或校验冻结图内容（只随请求落账并交给回调/适配器）；仅复用
// 进程内按动作认领，跨进程/跨节点恰好一次依赖适配器按动作号持久证据；recorded-only
// 转 started/processed 需后续扫描或调用 Inspect 对账，本接口不启动后台重试；不保证
// 已开始外部动作的瞬时撤回；真实适配器需保证 unknown 不伪装 not_found。

var (
	ErrProjectActionSubmitInvalid      = errors.New("project action submit: invalid request")
	ErrProjectActionSubmitGateRequired = errors.New("project action submit: authorization callback required")
	ErrProjectActionSubmitDenied       = errors.New("project action submit: denied")
	ErrProjectActionSubmitDependency   = errors.New("project action submit: dependency not ready")
	ErrProjectActionSubmitRevoked      = errors.New("project action submit: revoked")
	ErrProjectActionSubmitConflict     = errors.New("project action submit: action id conflict")
	ErrProjectActionSubmitUnknown      = errors.New("project action submit: external result unknown")
)

type ProjectActionSubmitRequest struct {
	RootID            string `json:"root_id"`
	ProjectID         string `json:"project_id"`
	ContextKey        string `json:"context_key"`
	DecisionID        string `json:"decision_id"`
	ActionSeq         int    `json:"action_seq"`
	TaskID            string `json:"task_id"`
	GraphDigest       string `json:"graph_digest"`
	ExpectedVersion   int64  `json:"expected_version"`
	BindingGeneration int64  `json:"binding_generation"`
}

// ProjectAction 是派生动作号后的稳定动作身份，传给检查回调与执行适配器。
type ProjectAction struct {
	ActionID          string `json:"action_id"`
	RootID            string `json:"root_id"`
	ProjectID         string `json:"project_id"`
	ContextKey        string `json:"context_key"`
	DecisionID        string `json:"decision_id"`
	ActionSeq         int    `json:"action_seq"`
	TaskID            string `json:"task_id"`
	GraphDigest       string `json:"graph_digest"`
	ExpectedVersion   int64  `json:"expected_version"`
	BindingGeneration int64  `json:"binding_generation"`
}

type ProjectActionSubmitGate struct {
	Authorize    func(ctx context.Context, action ProjectAction) error
	Dependencies func(ctx context.Context, action ProjectAction) error
	Revoked      func(ctx context.Context, action ProjectAction) (bool, error)
}

type ProjectActionSubmitOptions struct {
	Gate    ProjectActionSubmitGate
	Claimer string
}

type ProjectActionExecutionState string

const (
	ProjectActionExecutionNotFound  ProjectActionExecutionState = "not_found"
	ProjectActionExecutionRecorded  ProjectActionExecutionState = "recorded"
	ProjectActionExecutionStarted   ProjectActionExecutionState = "started"
	ProjectActionExecutionProcessed ProjectActionExecutionState = "processed"
	ProjectActionExecutionUnknown   ProjectActionExecutionState = "unknown"
)

type ProjectActionExecutionReceipt struct {
	Status       ProjectActionExecutionState `json:"status"`
	RunID        string                      `json:"run_id,omitempty"`
	EvidenceJSON string                      `json:"evidence_json,omitempty"`
}

type ProjectActionExecutionEvidence struct {
	ActionID     string                      `json:"action_id"`
	State        ProjectActionExecutionState `json:"state"`
	RunID        string                      `json:"run_id,omitempty"`
	EvidenceJSON string                      `json:"evidence_json,omitempty"`
}

// ProjectActionExecutor 是外部执行端适配器。Lookup 必须只读，且不得产生副作用。
type ProjectActionExecutor interface {
	Execute(ctx context.Context, action ProjectAction) (ProjectActionExecutionReceipt, error)
	Lookup(ctx context.Context, actionID string) (ProjectActionExecutionEvidence, error)
}

type ProjectActionSubmitState string

const (
	ProjectActionSubmitRecorded  ProjectActionSubmitState = "recorded"
	ProjectActionSubmitStarted   ProjectActionSubmitState = "started"
	ProjectActionSubmitProcessed ProjectActionSubmitState = "processed"
)

type ProjectActionSubmitResult struct {
	ActionID          string                   `json:"action_id"`
	ActionNo          int64                    `json:"action_no"`
	State             ProjectActionSubmitState `json:"state"`
	Recorded          bool                     `json:"recorded"`
	Started           bool                     `json:"started"`
	Processed         bool                     `json:"processed"`
	RunID             string                   `json:"run_id,omitempty"`
	EvidenceJSON      string                   `json:"evidence_json,omitempty"`
	ResubmitSuggested bool                     `json:"resubmit_suggested"`
}

type ProjectActionSubmitter struct {
	recovery *ProjectRecoveryStore
	executor ProjectActionExecutor
}

func NewProjectActionSubmitter(store *TaskStore, executor ProjectActionExecutor) *ProjectActionSubmitter {
	var recovery *ProjectRecoveryStore
	if store != nil {
		recovery = store.ProjectRecovery()
	}
	return &ProjectActionSubmitter{recovery: recovery, executor: executor}
}

// DeriveProjectActionSubmitID 从稳定决定身份与动作序号派生动作号；不含冻结图、
// 目标任务或版本，因此同号异图/异目标会在账本核对阶段被拒绝。
func DeriveProjectActionSubmitID(req ProjectActionSubmitRequest) string {
	key := strings.Join([]string{
		"project-action-submit",
		strings.TrimSpace(req.RootID),
		strings.TrimSpace(req.ProjectID),
		strings.TrimSpace(req.ContextKey),
		strings.TrimSpace(req.DecisionID),
		strconv.Itoa(req.ActionSeq),
	}, "\x00")
	sum := sha256.Sum256([]byte(key))
	return "pact-" + hex.EncodeToString(sum[:16])
}

type projectActionSubmitPayload struct {
	RootID            string `json:"root_id"`
	ProjectID         string `json:"project_id"`
	ContextKey        string `json:"context_key"`
	DecisionID        string `json:"decision_id"`
	ActionSeq         int    `json:"action_seq"`
	TaskID            string `json:"task_id"`
	GraphDigest       string `json:"graph_digest"`
	ExpectedVersion   int64  `json:"expected_version"`
	BindingGeneration int64  `json:"binding_generation"`
}

func normalizeProjectActionSubmitRequest(req ProjectActionSubmitRequest) (ProjectAction, string, error) {
	req.RootID = strings.TrimSpace(req.RootID)
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.ContextKey = strings.TrimSpace(req.ContextKey)
	req.DecisionID = strings.TrimSpace(req.DecisionID)
	req.TaskID = strings.TrimSpace(req.TaskID)
	req.GraphDigest = strings.TrimSpace(req.GraphDigest)
	if req.RootID == "" || req.ProjectID == "" || req.ContextKey == "" ||
		req.DecisionID == "" || req.TaskID == "" || req.GraphDigest == "" {
		return ProjectAction{}, "", fmt.Errorf("%w: root, project, context, decision, task and graph digest required", ErrProjectActionSubmitInvalid)
	}
	if req.ActionSeq < 0 || req.ExpectedVersion < 0 || req.BindingGeneration < 0 {
		return ProjectAction{}, "", fmt.Errorf("%w: action seq, expected version and binding generation must be non-negative", ErrProjectActionSubmitInvalid)
	}
	action := ProjectAction{
		ActionID: DeriveProjectActionSubmitID(req), RootID: req.RootID, ProjectID: req.ProjectID,
		ContextKey: req.ContextKey, DecisionID: req.DecisionID, ActionSeq: req.ActionSeq,
		TaskID: req.TaskID, GraphDigest: req.GraphDigest, ExpectedVersion: req.ExpectedVersion,
		BindingGeneration: req.BindingGeneration,
	}
	raw, err := json.Marshal(projectActionSubmitPayload{
		RootID: req.RootID, ProjectID: req.ProjectID, ContextKey: req.ContextKey,
		DecisionID: req.DecisionID, ActionSeq: req.ActionSeq, TaskID: req.TaskID,
		GraphDigest: req.GraphDigest, ExpectedVersion: req.ExpectedVersion,
		BindingGeneration: req.BindingGeneration,
	})
	if err != nil {
		return ProjectAction{}, "", fmt.Errorf("%w: encode payload: %v", ErrProjectActionSubmitInvalid, err)
	}
	return action, string(raw), nil
}

func (g *ProjectActionSubmitGate) validate() error {
	if g == nil || g.Authorize == nil || g.Dependencies == nil || g.Revoked == nil {
		return ErrProjectActionSubmitGateRequired
	}
	return nil
}

func (g *ProjectActionSubmitGate) check(ctx context.Context, action ProjectAction) error {
	if err := g.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.Authorize(ctx, action); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: authorize: %w", ErrProjectActionSubmitDenied, err)
	}
	if err := g.Dependencies(ctx, action); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: dependencies: %w", ErrProjectActionSubmitDependency, err)
	}
	revoked, err := g.Revoked(ctx, action)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: revoke check: %w", ErrProjectActionSubmitRevoked, err)
	}
	if revoked {
		return ErrProjectActionSubmitRevoked
	}
	return ctx.Err()
}

func normalizeProjectActionEvidence(actionID string, ev ProjectActionExecutionEvidence) (ProjectActionExecutionEvidence, error) {
	ev.ActionID = strings.TrimSpace(ev.ActionID)
	if ev.ActionID == "" {
		ev.ActionID = actionID
	}
	ev.State = ProjectActionExecutionState(strings.ToLower(strings.TrimSpace(string(ev.State))))
	ev.RunID = strings.TrimSpace(ev.RunID)
	switch ev.State {
	case ProjectActionExecutionNotFound, ProjectActionExecutionRecorded:
		return ev, nil
	case ProjectActionExecutionStarted, ProjectActionExecutionProcessed:
		if ev.RunID == "" {
			return ev, fmt.Errorf("%w: %s %s evidence has no actual run id", ErrProjectActionSubmitUnknown, actionID, ev.State)
		}
		return ev, nil
	default:
		return ev, fmt.Errorf("%w: %s evidence state %q", ErrProjectActionSubmitUnknown, actionID, ev.State)
	}
}

func lookupProjectActionEvidence(ctx context.Context, executor ProjectActionExecutor, actionID string) (ProjectActionExecutionEvidence, error) {
	ev, err := executor.Lookup(ctx, actionID)
	if err != nil {
		return ProjectActionExecutionEvidence{}, fmt.Errorf("%w: lookup %s: %w", ErrProjectActionSubmitUnknown, actionID, err)
	}
	return normalizeProjectActionEvidence(actionID, ev)
}

func normalizeProjectActionReceipt(receipt ProjectActionExecutionReceipt) (ProjectActionExecutionReceipt, error) {
	receipt.Status = ProjectActionExecutionState(strings.ToLower(strings.TrimSpace(string(receipt.Status))))
	receipt.RunID = strings.TrimSpace(receipt.RunID)
	switch receipt.Status {
	case ProjectActionExecutionRecorded:
		return receipt, nil
	case ProjectActionExecutionStarted, ProjectActionExecutionProcessed:
		if receipt.RunID == "" {
			return receipt, fmt.Errorf("%w: execute receipt %s has no actual run id", ErrProjectActionSubmitUnknown, receipt.Status)
		}
		return receipt, nil
	default:
		return receipt, fmt.Errorf("%w: execute receipt state %q", ErrProjectActionSubmitUnknown, receipt.Status)
	}
}

type projectActionSubmitRuntime struct {
	action      ProjectAction
	executor    ProjectActionExecutor
	gate        *ProjectActionSubmitGate
	receipt     ProjectActionExecutionReceipt
	hasReceipt  bool
	evidence    ProjectActionExecutionEvidence
	hasEvidence bool
}

func (r *projectActionSubmitRuntime) Written(context.Context, ProjectResponsibilityRecord) (bool, error) {
	return true, nil
}

func (r *projectActionSubmitRuntime) Write(context.Context, ProjectResponsibilityRecord) error {
	return nil
}

func (r *projectActionSubmitRuntime) Delivered(ctx context.Context, _ ProjectResponsibilityRecord) (bool, error) {
	ev, err := lookupProjectActionEvidence(ctx, r.executor, r.action.ActionID)
	if err != nil {
		return false, err
	}
	if ev.State == ProjectActionExecutionNotFound {
		return false, nil
	}
	r.evidence, r.hasEvidence = ev, true
	return true, nil
}

func (r *projectActionSubmitRuntime) Deliver(ctx context.Context, _ ProjectResponsibilityRecord) error {
	// 授权/依赖/撤销在真正副作用前复核，覆盖预检与执行之间的状态变化。
	if err := r.gate.check(ctx, r.action); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	receipt, err := r.executor.Execute(ctx, r.action)
	if err != nil {
		ev, lookupErr := lookupProjectActionEvidence(ctx, r.executor, r.action.ActionID)
		if lookupErr != nil {
			return fmt.Errorf("%w: execute failed: %w; lookup: %w", ErrProjectActionSubmitUnknown, err, lookupErr)
		}
		switch ev.State {
		case ProjectActionExecutionRecorded, ProjectActionExecutionStarted, ProjectActionExecutionProcessed:
			r.evidence, r.hasEvidence = ev, true
			return nil
		default:
			return err
		}
	}
	normalized, err := normalizeProjectActionReceipt(receipt)
	if err != nil {
		return err
	}
	r.receipt, r.hasReceipt = normalized, true
	return nil
}

func (r *projectActionSubmitRuntime) knownEvidence() (ProjectActionExecutionEvidence, bool) {
	if r.hasEvidence {
		return r.evidence, true
	}
	if r.hasReceipt {
		return ProjectActionExecutionEvidence{
			ActionID: r.action.ActionID, State: r.receipt.Status,
			RunID: r.receipt.RunID, EvidenceJSON: r.receipt.EvidenceJSON,
		}, true
	}
	return ProjectActionExecutionEvidence{}, false
}

func (r *projectActionSubmitRuntime) Acted(ctx context.Context, _ ProjectResponsibilityRecord) (bool, error) {
	if ev, ok := r.knownEvidence(); ok {
		return ev.State != ProjectActionExecutionNotFound, nil
	}
	ev, err := lookupProjectActionEvidence(ctx, r.executor, r.action.ActionID)
	if err != nil {
		return false, err
	}
	if ev.State == ProjectActionExecutionNotFound {
		return false, nil
	}
	r.evidence, r.hasEvidence = ev, true
	return true, nil
}

func (r *projectActionSubmitRuntime) Act(ctx context.Context, _ ProjectResponsibilityRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ev, ok := r.knownEvidence(); ok && ev.State != ProjectActionExecutionNotFound {
		return nil
	}
	return fmt.Errorf("%w: executor did not confirm action disposition", ErrProjectActionSubmitUnknown)
}

// Submit 记录并提交单个动作。它不等待 Router 整轮结束：执行回执一旦可查即返回。
// 账本完成只表示登记与交接已落账，结果状态始终以只读证据为准，recorded 不报启动。
func (s *ProjectActionSubmitter) Submit(ctx context.Context, req ProjectActionSubmitRequest, opts ProjectActionSubmitOptions) (ProjectActionSubmitResult, error) {
	action, payloadJSON, err := normalizeProjectActionSubmitRequest(req)
	if err != nil {
		return ProjectActionSubmitResult{}, err
	}
	if s == nil || s.recovery == nil || s.executor == nil {
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: submitter store and executor required", ErrProjectActionSubmitInvalid)
	}
	if err := opts.Gate.check(ctx, action); err != nil {
		return ProjectActionSubmitResult{}, err
	}
	rec := ProjectResponsibilityRecord{
		ActionID: action.ActionID, ActionNo: int64(action.ActionSeq),
		RootID: action.RootID, ProjectID: action.ProjectID, TaskID: action.TaskID,
		PayloadJSON: payloadJSON,
	}
	gate := opts.Gate
	runtime := &projectActionSubmitRuntime{action: action, executor: s.executor, gate: &gate}
	stored, err := s.recovery.RunResponsibility(ctx, rec, runtime, ProjectRecoveryOptions{Claimer: strings.TrimSpace(opts.Claimer)})
	if err != nil {
		if errors.Is(err, ErrProjectRecoveryConflict) {
			return ProjectActionSubmitResult{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitConflict, err)
		}
		return ProjectActionSubmitResult{}, err
	}
	return s.resolveSubmitResult(ctx, action, stored, runtime)
}

func (s *ProjectActionSubmitter) resolveSubmitResult(ctx context.Context, action ProjectAction, stored ProjectResponsibilityRecord, runtime *projectActionSubmitRuntime) (ProjectActionSubmitResult, error) {
	ev, err := lookupProjectActionEvidence(ctx, s.executor, action.ActionID)
	if err != nil {
		return ProjectActionSubmitResult{}, err
	}
	res := ProjectActionSubmitResult{ActionID: action.ActionID, ActionNo: stored.ActionNo}
	switch ev.State {
	case ProjectActionExecutionNotFound:
		if runtime != nil && runtime.hasReceipt {
			if runtime.receipt.Status == ProjectActionExecutionRecorded {
				res.State, res.Recorded = ProjectActionSubmitRecorded, true
				return res, nil
			}
			return ProjectActionSubmitResult{}, fmt.Errorf("%w: execute receipt %s missing from read-only lookup", ErrProjectActionSubmitUnknown, runtime.receipt.RunID)
		}
		if stored.State == ProjectResponsibilityCompleted {
			res.State, res.Recorded = ProjectActionSubmitRecorded, true
			return res, nil
		}
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: action %s not found after submission", ErrProjectActionSubmitUnknown, action.ActionID)
	case ProjectActionExecutionRecorded:
		res.State, res.Recorded, res.EvidenceJSON = ProjectActionSubmitRecorded, true, ev.EvidenceJSON
	case ProjectActionExecutionStarted:
		res.State, res.Recorded, res.Started = ProjectActionSubmitStarted, true, true
		res.RunID, res.EvidenceJSON = ev.RunID, ev.EvidenceJSON
	case ProjectActionExecutionProcessed:
		res.State, res.Recorded, res.Started, res.Processed = ProjectActionSubmitProcessed, true, true, true
		res.RunID, res.EvidenceJSON = ev.RunID, ev.EvidenceJSON
	default:
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: unexpected evidence state %q", ErrProjectActionSubmitUnknown, ev.State)
	}
	return res, nil
}

// Inspect 只读对账：按动作号查询持久账本与实际执行证据，不调用 Execute。
func (s *ProjectActionSubmitter) Inspect(ctx context.Context, actionID string) (ProjectActionSubmitResult, error) {
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: action id required", ErrProjectActionSubmitInvalid)
	}
	if s == nil || s.recovery == nil || s.executor == nil {
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: submitter store and executor required", ErrProjectActionSubmitInvalid)
	}
	rec, recErr := s.recovery.GetResponsibility(ctx, actionID)
	hasRec := recErr == nil
	if recErr != nil && !errors.Is(recErr, ErrProjectRecoveryNotFound) {
		return ProjectActionSubmitResult{}, recErr
	}
	ev, err := lookupProjectActionEvidence(ctx, s.executor, actionID)
	if err != nil {
		return ProjectActionSubmitResult{}, err
	}
	res := ProjectActionSubmitResult{ActionID: actionID}
	if hasRec {
		res.ActionNo = rec.ActionNo
	}
	switch ev.State {
	case ProjectActionExecutionNotFound:
		if !hasRec {
			return ProjectActionSubmitResult{}, fmt.Errorf("%w: %s", ErrProjectRecoveryNotFound, actionID)
		}
		res.State, res.Recorded = ProjectActionSubmitRecorded, true
	case ProjectActionExecutionRecorded:
		res.State, res.Recorded, res.EvidenceJSON = ProjectActionSubmitRecorded, true, ev.EvidenceJSON
	case ProjectActionExecutionStarted:
		res.State, res.Recorded, res.Started = ProjectActionSubmitStarted, true, true
		res.RunID, res.EvidenceJSON = ev.RunID, ev.EvidenceJSON
	case ProjectActionExecutionProcessed:
		res.State, res.Recorded, res.Started, res.Processed = ProjectActionSubmitProcessed, true, true, true
		res.RunID, res.EvidenceJSON = ev.RunID, ev.EvidenceJSON
	default:
		return ProjectActionSubmitResult{}, fmt.Errorf("%w: unexpected evidence state %q", ErrProjectActionSubmitUnknown, ev.State)
	}
	return res, nil
}
