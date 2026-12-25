package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// projectRunflowActionExecutor 把 ProjectActionExecutor 窄接口适配到既有
// Runflow 启动入口：同一 action_id 映射到确定性 Run ID 与路由启动账本，
// Lookup 只读 Run 表/启动账本，绝不重新执行。
type projectRunflowActionExecutor struct {
	svc    *Service
	store  *TaskStore
	rootID string
}

func newProjectRunflowActionExecutor(svc *Service, store *TaskStore, rootID string) (*projectRunflowActionExecutor, error) {
	if svc == nil || store == nil || strings.TrimSpace(rootID) == "" {
		return nil, errors.New("project action: runflow executor requires service, store and root")
	}
	return &projectRunflowActionExecutor{svc: svc, store: store, rootID: strings.TrimSpace(rootID)}, nil
}

func (e *projectRunflowActionExecutor) Execute(ctx context.Context, action ProjectAction) (ProjectActionExecutionReceipt, error) {
	if e == nil || e.svc == nil || e.store == nil {
		return ProjectActionExecutionReceipt{}, errors.New("project action: runflow executor unavailable")
	}
	if strings.TrimSpace(action.ActionID) == "" || strings.TrimSpace(action.DecisionID) == "" ||
		strings.TrimSpace(action.TaskID) == "" || strings.TrimSpace(action.GraphDigest) == "" {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("%w: incomplete action identity", ErrProjectActionSubmitInvalid)
	}
	_, payload, err := loadProjectActionDecision(ctx, e.store, action)
	if err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	task, err := e.store.GetTask(ctx, action.TaskID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: load target task: %w", err)
	}
	if task.RootID != action.RootID || task.RootID != e.rootID {
		return ProjectActionExecutionReceipt{}, errors.New("project action: target task is outside executor root")
	}
	if err := verifyStoredProjectBinding(ctx, e.store, payload.Ref, payload.OwnerID, action.TaskID); err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	authorized, err := projectActionAuthorized(ctx, e.store, payload.Ref, action.ActionID, projectActionScopeStartWorkflow)
	if err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	if !authorized {
		return ProjectActionExecutionReceipt{}, ErrProjectActionNotAuthorized
	}
	revoked, err := projectActionRevoked(ctx, e.store, payload.Ref, action.ActionID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	if revoked {
		return ProjectActionExecutionReceipt{}, ErrProjectActionSubmitRevoked
	}
	activity, err := e.svc.ActivityServiceForRoot(action.RootID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: activity service: %w", err)
	}
	decision := &RouterDecision{ID: action.ActionID, TaskID: action.TaskID}
	launch := RouterAction{Kind: RouterActionRunWorkflow, Seq: 0, SessionMode: payload.SessionMode}
	if err := activity.dispatchRouteLaunchStructured(ctx, decision, launch, func(runID string) error {
		freshTask, err := e.store.GetTask(ctx, action.TaskID)
		if err != nil {
			return err
		}
		if freshTask.RootID != action.RootID {
			return errors.New("project action: target task root changed before launch")
		}
		return activity.beginRunflowVersionStructured(ctx, freshTask, payload.WorkflowVersion, "",
			payload.SessionMode, runID)
	}); err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: start runflow: %w", err)
	}
	runID := routeLaunchRunID(action.ActionID, 0)
	run, err := e.store.RunflowByID(ctx, runID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: confirm started run %s: %w", runID, err)
	}
	evidence, err := json.Marshal(struct {
		ActionID    string `json:"action_id"`
		TaskID      string `json:"task_id"`
		RunID       string `json:"run_id"`
		GraphDigest string `json:"graph_digest"`
	}{action.ActionID, run.TaskID, run.ID, action.GraphDigest})
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: encode evidence: %w", err)
	}
	return ProjectActionExecutionReceipt{
		Status: ProjectActionExecutionStarted, RunID: run.ID, EvidenceJSON: string(evidence),
	}, nil
}

func (e *projectRunflowActionExecutor) Lookup(ctx context.Context, actionID string) (ProjectActionExecutionEvidence, error) {
	actionID = strings.TrimSpace(actionID)
	if e == nil || e.store == nil || e.store.db == nil || actionID == "" {
		return ProjectActionExecutionEvidence{}, errors.New("project action: lookup requires store and action id")
	}
	runID := routeLaunchRunID(actionID, 0)
	effect, effectErr := NewRouterStore(e.store.db).RouteLaunchEffect(ctx, actionID, 0)
	if effectErr != nil && !errors.Is(effectErr, ErrRouterLaunchEffectNotFound) {
		return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: load launch effect: %w", effectErr)
	}
	if effectErr == nil {
		if effect.Kind != string(RouterActionRunWorkflow) {
			return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: launch kind mismatch %q", effect.Kind)
		}
		if effect.RunID != "" && effect.RunID != runID {
			return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: launch effect run %q != %q", effect.RunID, runID)
		}
	}
	run, err := e.store.RunflowByID(ctx, runID)
	if err == nil {
		evidence, merr := json.Marshal(struct {
			ActionID  string `json:"action_id"`
			TaskID    string `json:"task_id"`
			RunID     string `json:"run_id"`
			GraphHash string `json:"graph_hash"`
		}{actionID, run.TaskID, run.ID, run.GraphHash})
		if merr != nil {
			return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: encode lookup evidence: %w", merr)
		}
		return ProjectActionExecutionEvidence{
			ActionID: actionID, State: ProjectActionExecutionStarted, RunID: run.ID, EvidenceJSON: string(evidence),
		}, nil
	}
	if !errors.Is(err, ErrRunflowNotFound) {
		return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: lookup run: %w", err)
	}
	if effectErr == nil && effect.Started {
		return ProjectActionExecutionEvidence{}, fmt.Errorf("project action: launch ledger started but run %s is missing", runID)
	}
	return ProjectActionExecutionEvidence{ActionID: actionID, State: ProjectActionExecutionNotFound}, nil
}
