package mindfs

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
	if err := checkProjectTaskDependenciesReady(ctx, e.store, task); err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitDependency, err)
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
	existing, err := e.Lookup(ctx, action.ActionID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	if existing.State != ProjectActionExecutionStarted {
		ctx = e.withVerifiedStage(ctx, task)
		if err := preflightProjectRunRestart(ctx, e.store, action.TaskID); err != nil {
			return ProjectActionExecutionReceipt{}, err
		}
		if err := e.preflightProjectTaskWorkspace(ctx, action.TaskID, payload.WorkflowVersion.Graph); err != nil {
			return ProjectActionExecutionReceipt{}, err
		}
	}
	cutover, bound, err := resolveTaskCutoverBinding(ctx, e.store, action.RootID, action.TaskID)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: %w", err)
	}
	if !bound {
		return e.executeUnboundProjectAction(ctx, action, payload)
	}
	if strings.TrimSpace(action.ProjectID) != strings.TrimSpace(cutover.Binding.ProjectID) {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("%w: action project %q != task binding project %q",
			ErrProjectCutoverTargetMismatch, action.ProjectID, cutover.Binding.ProjectID)
	}
	claim, effectID, err := claimCutoverExecution(ctx, e.store, cutover,
		ProjectCutoverSideProject, action.DecisionID, action.ActionSeq)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: %w", err)
	}
	if claim.Replayed {
		return replayProjectActionCutover(ctx, e.store, claim, effectID, action)
	}
	if err := e.precheckClaimedProjectRun(ctx, action); err != nil {
		return ProjectActionExecutionReceipt{}, settleCutoverUnknownWithError(
			ctx, e.store, cutover, effectID, ProjectCutoverSideProject, err)
	}
	run, err := e.startProjectActionRun(ctx, action, payload)
	if err != nil {
		return ProjectActionExecutionReceipt{}, settleCutoverUnknownWithError(
			ctx, e.store, cutover, effectID, ProjectCutoverSideProject, err)
	}
	if run.TaskID != action.TaskID || strings.TrimSpace(run.GraphHash) == "" ||
		run.GraphHash != action.GraphDigest || WorkflowGraphHash(run.Graph) != run.GraphHash {
		err := fmt.Errorf("%w: run %s task=%s graph digest %q, want task=%s digest=%q",
			ErrProjectCutoverEvidenceMissing, run.ID, run.TaskID, run.GraphHash,
			action.TaskID, action.GraphDigest)
		return ProjectActionExecutionReceipt{}, settleCutoverUnknownWithError(
			ctx, e.store, cutover, effectID, ProjectCutoverSideProject, err)
	}
	ev := projectCutoverExecutionEvidence{
		Version: cutoverExecutionEvidenceVersion, EffectID: effectID,
		Side: string(ProjectCutoverSideProject), Entrypoint: cutoverExecutionEntryProject,
		DecisionID: action.DecisionID, ActionSeq: action.ActionSeq,
		Kind: string(RouterActionRunWorkflow), ActionID: action.ActionID,
		TaskID: action.TaskID, RunID: run.ID, GraphDigest: run.GraphHash,
	}
	raw, err := marshalCutoverExecutionEvidence(ev)
	if err != nil {
		return ProjectActionExecutionReceipt{}, settleCutoverUnknownWithError(
			ctx, e.store, cutover, effectID, ProjectCutoverSideProject, err)
	}
	if err := settleCutoverExecution(ctx, e.store, cutover, effectID, ProjectCutoverSideProject,
		ProjectCutoverOutcomeResolved, raw, run.ID); err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: record resolved effect: %w", err)
	}
	return ProjectActionExecutionReceipt{
		Status: ProjectActionExecutionStarted, RunID: run.ID, EvidenceJSON: raw,
	}, nil
}

func (e *projectRunflowActionExecutor) executeUnboundProjectAction(
	ctx context.Context,
	action ProjectAction,
	payload projectActionDecisionPayload,
) (ProjectActionExecutionReceipt, error) {
	run, err := e.startProjectActionRun(ctx, action, payload)
	if err != nil {
		return ProjectActionExecutionReceipt{}, err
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

func (e *projectRunflowActionExecutor) startProjectActionRun(
	ctx context.Context,
	action ProjectAction,
	payload projectActionDecisionPayload,
) (*Runflow, error) {
	activity, err := e.svc.ActivityServiceForRoot(action.RootID)
	if err != nil {
		return nil, fmt.Errorf("project action: activity service: %w", err)
	}
	task, err := e.store.GetTask(ctx, action.TaskID)
	if err != nil {
		return nil, err
	}
	if err := checkProjectActionSelection(ctx, e.store, activity, task, projectActionSourceWorkflow(payload)); err != nil {
		return nil, err
	}
	if err := e.prepareProjectTaskWorkspace(ctx, action.TaskID, payload.WorkflowVersion.Graph); err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, projectRunStartFactKey{}, true)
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
		if IsBuiltInWorkflowID(payload.WorkflowVersion.WorkflowID) {
			graph := payload.WorkflowVersion.Graph
			if len(graph.Nodes) != 1 {
				return ErrProjectActionSubmitInvalid
			}
			node := graph.Nodes[0]
			body, _ := node.Params["prompt"].(string)
			source := projectActionSourceWorkflow(payload)
			originalBody, _ := source.Graph.Nodes[0].Params["prompt"].(string)
			var fields projectSelection
			raw, err := json.Marshal(node.Params)
			if err != nil || json.Unmarshal(raw, &fields) != nil {
				return ErrProjectActionSubmitInvalid
			}
			selection := fields.turnSelection()
			selection = activity.resolveBuiltInSelection(ctx, task.ID, selection)
			if !sameProjectDirect(selection, originalBody, source) {
				return ErrProjectActionSubmitInvalid
			}
			return activity.beginBuiltInTurnStructured(ctx, freshTask, body, "", selection, runID)
		}
		return activity.beginRunflowVersionStructured(ctx, freshTask, payload.WorkflowVersion, "",
			payload.SessionMode, runID)
	}); err != nil {
		return nil, fmt.Errorf("project action: start runflow: %w", err)
	}
	runID := routeLaunchRunID(action.ActionID, 0)
	run, err := e.store.RunflowByID(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("project action: confirm started run %s: %w", runID, err)
	}
	return run, nil
}

func (e *projectRunflowActionExecutor) precheckClaimedProjectRun(ctx context.Context, action ProjectAction) error {
	runID := routeLaunchRunID(action.ActionID, 0)
	if runID == "" {
		return nil
	}
	run, err := e.store.RunflowByID(ctx, runID)
	if errors.Is(err, ErrRunflowNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("project cutover: precheck project run %s: %w", runID, err)
	}
	if run.TaskID != action.TaskID {
		return fmt.Errorf("%w: pre-existing run %s belongs to task %s, want %s",
			ErrProjectCutoverEvidenceMissing, run.ID, run.TaskID, action.TaskID)
	}
	if strings.TrimSpace(run.GraphHash) == "" || run.GraphHash != action.GraphDigest ||
		WorkflowGraphHash(run.Graph) != run.GraphHash {
		return fmt.Errorf("%w: pre-existing run %s graph digest %q != expected %q",
			ErrProjectCutoverEvidenceMissing, run.ID, run.GraphHash, action.GraphDigest)
	}
	return fmt.Errorf("%w: run %s already exists before claimed project launch",
		ErrProjectCutoverEvidenceMissing, run.ID)
}

func replayProjectActionCutover(
	ctx context.Context,
	store *TaskStore,
	claim ProjectCutoverClaim,
	effectID string,
	action ProjectAction,
) (ProjectActionExecutionReceipt, error) {
	identity := cutoverExecutionIdentity{
		EffectID: effectID, Side: ProjectCutoverSideProject, Entrypoint: cutoverExecutionEntryProject,
		DecisionID: action.DecisionID, ActionSeq: action.ActionSeq,
		Kind: string(RouterActionRunWorkflow), ActionID: action.ActionID,
		TaskID: action.TaskID, ExpectedGraphDigest: action.GraphDigest, RequireRun: true,
	}
	_, run, err := verifyCutoverClaimEvidence(ctx, store, claim, identity)
	if err != nil {
		return ProjectActionExecutionReceipt{}, fmt.Errorf("project action: %w", err)
	}
	return ProjectActionExecutionReceipt{
		Status: ProjectActionExecutionStarted, RunID: run.ID, EvidenceJSON: claim.EvidenceJSON,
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
