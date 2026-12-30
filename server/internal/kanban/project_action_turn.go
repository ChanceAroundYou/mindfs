package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
)

type projectActionToolArgs struct {
	Task        string              `json:"task,omitempty"`
	ActionSeq   *int                `json:"action_seq"`
	TaskID      string              `json:"task_id"`
	WorkflowID  string              `json:"workflow_id"`
	VersionID   string              `json:"version_id"`
	Graph       *WorkflowDefinition `json:"graph"`
	SessionMode string              `json:"session_mode"`
	DependsOn   []string            `json:"depends_on"`
}

type preparedProjectAction struct {
	request ProjectActionSubmitRequest
	gate    ProjectActionSubmitGate
}

func attachProjectActionTool(in *ProjectContextRunInput, turn *ProjectContextTurn) error {
	if in == nil || turn == nil || turn.holder == nil || turn.holder.service == nil {
		return errors.New("project action: turn service unavailable")
	}
	store := turn.holder.taskStore()
	if store == nil {
		return errors.New("project action: task store unavailable")
	}
	executor := in.ProjectAction.Executor
	if executor == nil {
		production, err := newProjectRunflowActionExecutor(turn.holder.service, store, turn.RootID)
		if err != nil {
			return err
		}
		executor = production
	}
	for _, tool := range in.Tools {
		if tool.Name == projectActionToolName {
			return fmt.Errorf("project action: tool %q already exposed", projectActionToolName)
		}
	}
	spec := RouterToolSpec{
		Name:        projectActionToolName,
		Description: "按 task（#编号或 ID）启动工作流。自动复用本回合同卡启动请求，按原参数重试。approval_requested 表示已提交审批，等待原卡结果，不要重复提案。recorded 只表示已登记，started 才带真实 run_id。同号重传只查原 Run，异图同号被拒。",
		Object:      RouterToolRunflow,
		Action:      string(RouterActionRunWorkflow),
		Class:       RouterToolWrite,
		Mutability:  RouterToolMutable,
		InputSchema: objectSchema(map[string]any{
			"task":       projectTaskSelectorSchema(),
			"action_seq": map[string]any{"type": "integer", "minimum": 0, "description": "兼容旧调用，默认自动生成"},
			"task_id":    map[string]any{"type": "string", "description": "兼容旧调用，不与 task 同传"},
			"depends_on": map[string]any{
				"type": "array", "items": map[string]any{"type": "string"},
				"description": "必须先 started/processed 的既有 action_id",
			},
			"workflow_id": map[string]any{"type": "string", "description": "目录 workflow id"},
			"version_id":  map[string]any{"type": "string", "description": "精确 workflow version id"},
			"graph":       map[string]any{"type": "object", "description": "内联 workflow 图快照"},
			"session_mode": map[string]any{
				"type": "string", "enum": []string{RouterSessionModeNew, RouterSessionModeContinue},
			},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			return executeProjectActionTool(ctx, turn, store, executor, in.ProjectAction.Pilot, raw)
		},
	}
	in.Tools = append(in.Tools, spec)
	if in.ProjectAction.Pilot != nil || turn.liveProjectTargets {
		return attachProjectCloseoutTools(in, turn, store, in.ProjectAction.Pilot)
	}
	return nil
}

func executeProjectActionTool(ctx context.Context, turn *ProjectContextTurn, store *TaskStore,
	executor ProjectActionExecutor, pilot *ProjectDialogActionPilot, raw json.RawMessage) (string, error) {
	ctxTurn, ok := ProjectContextTurnFromContext(ctx)
	if !ok || ctxTurn != turn || turn == nil {
		return "", errors.New("project action: tool invoked outside bound turn")
	}
	var args projectActionToolArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("project action: invalid arguments: %w", err)
	}
	if args.ActionSeq != nil && *args.ActionSeq < 0 {
		return "", fmt.Errorf("%w: action_seq must be non-negative", ErrProjectActionSubmitInvalid)
	}
	sessionMode := strings.TrimSpace(args.SessionMode)
	switch sessionMode {
	case "":
		sessionMode = RouterSessionModeNew
	case RouterSessionModeNew, RouterSessionModeContinue:
	default:
		return "", fmt.Errorf("%w: session_mode must be %q or %q",
			ErrProjectActionSubmitInvalid, RouterSessionModeNew, RouterSessionModeContinue)
	}
	deps, err := normalizeProjectActionDependencies(args.DependsOn)
	if err != nil {
		return "", err
	}
	var prepared preparedProjectAction
	func() {
		turn.actionMu.Lock()
		defer turn.actionMu.Unlock()
		prepared, err = prepareProjectActionLocked(ctx, turn, store, executor, pilot, args, sessionMode, deps)
	}()
	if err != nil {
		var completed *projectOwnerResult
		if errors.As(err, &completed) {
			data, marshalErr := json.Marshal(completed)
			return string(data), marshalErr
		}
		var ask *projectApprovalRequested
		if errors.As(err, &ask) {
			data, marshalErr := json.Marshal(struct {
				*projectApprovalRequested
				State   string `json:"state"`
				Started bool   `json:"started"`
				Note    string `json:"note"`
			}{ask, "approval_requested", false, "已提交原任务审批卡。此回执只确认请求已登记，执行状态以原卡和 Run 为准，请勿重提。"})
			return string(data), marshalErr
		}
		return "", err
	}
	result, err := NewProjectActionSubmitter(store, executor).Submit(ctx, prepared.request, ProjectActionSubmitOptions{
		Gate: prepared.gate, Claimer: "router-turn:" + turn.TurnID,
	})
	if err != nil {
		return "", err
	}
	reply := struct {
		ProjectActionSubmitResult
		DecisionID      string `json:"decision_id"`
		DecisionVersion int64  `json:"decision_version"`
		TaskID          string `json:"task_id"`
		GraphDigest     string `json:"graph_digest"`
	}{
		ProjectActionSubmitResult: result,
		DecisionID:                prepared.request.DecisionID,
		DecisionVersion:           prepared.request.ExpectedVersion,
		TaskID:                    prepared.request.TaskID,
		GraphDigest:               prepared.request.GraphDigest,
	}
	out, err := json.Marshal(reply)
	if err != nil {
		return "", fmt.Errorf("project action: encode tool reply: %w", err)
	}
	return string(out), nil
}

func normalizeProjectActionDependencies(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		dep := strings.TrimSpace(raw)
		if dep == "" {
			return nil, fmt.Errorf("%w: depends_on contains empty action id", ErrProjectActionSubmitInvalid)
		}
		if !seen[dep] {
			seen[dep] = true
			out = append(out, dep)
		}
	}
	sort.Strings(out)
	return out, nil
}

func prepareProjectActionLocked(ctx context.Context, turn *ProjectContextTurn, store *TaskStore,
	executor ProjectActionExecutor, pilot *ProjectDialogActionPilot, args projectActionToolArgs, sessionMode string, deps []string) (preparedProjectAction, error) {
	if err := turn.ValidateToolCall(ctx, projectActionToolName); err != nil {
		return preparedProjectAction{}, err
	}
	if err := verifyProjectTurnBinding(ctx, store, turn); err != nil {
		return preparedProjectAction{}, err
	}
	taskID := strings.TrimSpace(args.TaskID)
	if args.Task != "" {
		if taskID != "" {
			return preparedProjectAction{}, errors.New("TASK_SELECTOR_CONFLICT: use task alone")
		}
		id, err := resolveProjectSelector(ctx, store, turn, args.Task)
		if err != nil {
			return preparedProjectAction{}, err
		}
		taskID = id
	}
	if turn.TaskID != "" {
		if taskID != "" && taskID != turn.TaskID {
			return preparedProjectAction{}, fmt.Errorf("%w: task_id %q does not match bound task %q",
				ErrProjectActionSubmitInvalid, taskID, turn.TaskID)
		}
		taskID = turn.TaskID
	}
	if taskID == "" {
		return preparedProjectAction{}, fmt.Errorf("%w: task_id required in project main context", ErrProjectActionSubmitInvalid)
	}
	// A second graph for this card must not silently start another run.
	seq := projectAutoSeq(taskID)
	if args.ActionSeq != nil {
		seq = *args.ActionSeq
	}
	var pilotState ProjectCutoverState
	if turn.dialogTargets != nil || turn.liveProjectTargets {
		pilot = turn.projectTarget(ctx, taskID)
		if pilot == nil {
			if !turn.liveProjectTargets && turn.dialogPilot != nil {
				return preparedProjectAction{}, fmt.Errorf("%w: task %q is outside the turn targets (first %q)", ErrProjectDialogActionNotPiloted, taskID, turn.dialogPilot.TaskID)
			}
			return preparedProjectAction{}, fmt.Errorf("%w: task %q is not a currently managed project task", ErrProjectDialogActionNotPiloted, taskID)
		}
	}
	if pilot != nil {
		state, err := validateProjectDialogActionTarget(ctx, store, turn.holder.service, pilot,
			projectDialogMainBinding(turn), taskID)
		if err != nil {
			return preparedProjectAction{}, err
		}
		pilotState = state
	}
	if err := verifyStoredProjectBinding(ctx, store, turn.Ref, turn.OwnerID, taskID); err != nil {
		return preparedProjectAction{}, err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return preparedProjectAction{}, fmt.Errorf("project action: load target task: %w", err)
	}
	if task.RootID != turn.RootID {
		return preparedProjectAction{}, fmt.Errorf("%w: target task belongs to another root", ErrProjectActionSubmitInvalid)
	}
	editState, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return preparedProjectAction{}, err
	}
	if err := checkProjectTaskDependenciesReady(ctx, store, task); err != nil {
		return preparedProjectAction{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitDependency, err)
	}
	workflowID, versionID := strings.TrimSpace(args.WorkflowID), strings.TrimSpace(args.VersionID)
	if args.Graph != nil && (workflowID != "" || versionID != "") {
		return preparedProjectAction{}, fmt.Errorf("%w: give either graph or workflow_id/version_id, not both",
			ErrProjectActionSubmitInvalid)
	}
	if args.Graph == nil && workflowID == "" && versionID == "" {
		return preparedProjectAction{}, fmt.Errorf("%w: graph or workflow_id/version_id required",
			ErrProjectActionSubmitInvalid)
	}
	routeAction := RouterAction{Kind: RouterActionRunWorkflow, SessionMode: sessionMode}
	if args.Graph != nil {
		graph, err := sanitizeRouterGraph(args.Graph)
		if err != nil {
			return preparedProjectAction{}, fmt.Errorf("%w: %v", ErrProjectActionSubmitInvalid, err)
		}
		routeAction.Graph = graph
	} else {
		routeAction.WorkflowID, routeAction.VersionID = workflowID, versionID
	}
	activity, err := turn.holder.service.ActivityServiceForRoot(turn.RootID)
	if err != nil {
		return preparedProjectAction{}, fmt.Errorf("project action: activity service: %w", err)
	}
	var version WorkflowVersion
	pinned, err := projectQueuedWorkflowSnapshot(ctx, store, task.ID, versionID, workflowID)
	if err != nil {
		return preparedProjectAction{}, err
	}
	if pinned != nil && args.Graph == nil {
		version = *pinned
	} else {
		version, err = activity.resolveRouteWorkflowVersion(ctx, task, routeAction)
		if err != nil {
			return preparedProjectAction{}, fmt.Errorf("%w: resolve workflow: %v", ErrProjectActionSubmitInvalid, err)
		}
	}
	if err := checkProjectActionSelection(ctx, store, activity, task, version); err != nil {
		return preparedProjectAction{}, err
	}
	sourceVersion := version
	version = projectTaskEditWorkflowVersion(version, editState)
	digest := WorkflowGraphHash(version.Graph)
	if digest == "" || len(version.Graph.Nodes) == 0 {
		return preparedProjectAction{}, fmt.Errorf("%w: frozen workflow graph unavailable", ErrProjectActionSubmitInvalid)
	}
	payload := projectActionDecisionPayload{
		Version: projectActionPayloadVersion, Ref: turn.Ref,
		RootID: turn.RootID, ProjectID: turn.ProjectID, ContextKey: turn.ContextKey, OwnerID: turn.OwnerID,
		BindingGeneration: turn.Ref.Revision, ActionSeq: seq, TaskID: taskID, GraphDigest: digest,
		SessionMode: sessionMode, DependsOn: deps,
		EditRevision: editState.Revision, Goal: editState.Goal, Acceptance: append([]string(nil), editState.Acceptance...),
		WorkflowVersion: version,
	}
	if WorkflowGraphHash(sourceVersion.Graph) != digest {
		payload.SourceWorkflow = &sourceVersion
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return preparedProjectAction{}, fmt.Errorf("project action: encode decision payload: %w", err)
	}
	if strings.TrimSpace(turn.TurnID) == "" {
		return preparedProjectAction{}, errors.New("project action: turn id required")
	}
	decisionID := turn.TurnID + ":action:" + strconv.Itoa(seq)
	requestID := decisionID + ":decision"
	decision, found, err := loadProjectDecisionByRequest(ctx, store.db, requestID)
	if err != nil {
		return preparedProjectAction{}, err
	}
	if found {
		if decision.ProjectID != turn.ProjectID || decision.DecisionID != decisionID ||
			decision.Kind != projectActionDecisionKind || decision.PayloadJSON != string(payloadJSON) {
			return preparedProjectAction{}, fmt.Errorf("%w: action number %d already froze a different request",
				ErrProjectActionSubmitConflict, seq)
		}
	} else {
		if pilot != nil {
			probe := DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
				RootID: turn.RootID, ProjectID: turn.ProjectID, ContextKey: turn.ContextKey,
				DecisionID: decisionID, ActionSeq: seq,
			})
			intent := projectActionIntentContext{
				Snapshot: projectActionSnapshot{decisionID, turn.AuthorizationVersion(), string(payloadJSON)},
				Pilot:    pilot, TaskID: taskID, GraphDigest: digest,
				ActionSeq: seq, CutoverGeneration: pilotState.Generation,
			}
			if err := requireProjectDialogActionAuthorization(ctx, turn, store, probe, intent); err != nil {
				return preparedProjectAction{}, err
			}
		}
		decision, err = turn.holder.CommitProjectContextAction(ctx, turn, ProjectContextAction{
			DecisionID: decisionID, RequestID: requestID,
			Kind: projectActionDecisionKind, PayloadJSON: string(payloadJSON),
		})
		if err != nil {
			if errors.Is(err, ErrProjectRequestConflict) {
				return preparedProjectAction{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitConflict, err)
			}
			return preparedProjectAction{}, err
		}
	}
	req := ProjectActionSubmitRequest{
		RootID: turn.RootID, ProjectID: turn.ProjectID, ContextKey: turn.ContextKey,
		DecisionID: decision.DecisionID, ActionSeq: seq, TaskID: taskID,
		GraphDigest: digest, ExpectedVersion: decision.Version, BindingGeneration: turn.Ref.Revision,
	}
	actionID := DeriveProjectActionSubmitID(req)
	if pilot == nil {
		// 旧直接提交路径保持原行为；显式试点绝不代写 action_id 授权。
		if err := NewProjectOwnership(store, turn.Ref.NodeID, nil).RecordAuthorizedAction(ctx, turn.Ref, ProjectAuthorizedAction{
			ActionID: actionID, Scope: projectActionScopeStartWorkflow,
		}); err != nil {
			return preparedProjectAction{}, fmt.Errorf("project action: record authorized action: %w", err)
		}
	}
	return preparedProjectAction{
		request: req,
		gate:    newProjectActionSubmitGateWithExecutor(turn, store, executor, pilot),
	}, nil
}

func newProjectActionSubmitGateWithExecutor(turn *ProjectContextTurn, store *TaskStore,
	executor ProjectActionExecutor, pilot *ProjectDialogActionPilot) ProjectActionSubmitGate {
	return ProjectActionSubmitGate{
		Authorize: func(ctx context.Context, action ProjectAction) error {
			if turn == nil {
				return errors.New("project action: turn unavailable")
			}
			turn.actionMu.Lock()
			defer turn.actionMu.Unlock()
			if err := turn.ValidateToolCall(ctx, projectActionToolName); err != nil {
				return err
			}
			if err := verifyProjectTurnBinding(ctx, store, turn); err != nil {
				return err
			}
			if action.ProjectID != turn.ProjectID || action.RootID != turn.RootID ||
				action.ContextKey != turn.ContextKey || action.BindingGeneration != turn.Ref.Revision {
				return errors.New("project action: submitted identity does not match bound turn")
			}
			if err := verifyStoredProjectBinding(ctx, store, turn.Ref, turn.OwnerID, action.TaskID); err != nil {
				return err
			}
			if pilot != nil {
				if _, err := validateProjectDialogActionTarget(ctx, store, turn.holder.service, pilot,
					projectDialogMainBinding(turn), action.TaskID); err != nil {
					return err
				}
			}
			_, payload, err := loadProjectActionDecision(ctx, store, action)
			if err != nil {
				return err
			}
			if payload.Ref != turn.Ref || payload.OwnerID != turn.OwnerID ||
				payload.BindingGeneration != turn.Ref.Revision {
				return errors.New("project action: decision binding does not match turn")
			}
			authorized, err := projectActionAuthorized(ctx, store, turn.Ref, action.ActionID, projectActionScopeStartWorkflow)
			if err != nil {
				return err
			}
			if !authorized {
				if pilot != nil {
					denied := fmt.Errorf("%w: action_id=%s scope=%s reason=no_matching_authorization",
						ErrProjectActionNotAuthorized, action.ActionID, projectActionScopeStartWorkflow)
					log.Printf("[router] project_dialog.action.denied project=%s action=%s scope=%s reason=%v",
						turn.ProjectID, action.ActionID, projectActionScopeStartWorkflow, denied)
					return denied
				}
				return ErrProjectActionNotAuthorized
			}
			return nil
		},
		Dependencies: func(ctx context.Context, action ProjectAction) error {
			task, err := store.GetTask(ctx, action.TaskID)
			if err != nil {
				return err
			}
			if err := checkProjectTaskDependenciesReady(ctx, store, task); err != nil {
				return fmt.Errorf("%w: %w", ErrProjectActionSubmitDependency, err)
			}
			return checkProjectActionDependencies(ctx, store, executor, action)
		},
		Revoked: func(ctx context.Context, action ProjectAction) (bool, error) {
			return projectActionRevoked(ctx, store, turn.Ref, action.ActionID)
		},
	}
}

func checkProjectActionDependencies(ctx context.Context, store *TaskStore, executor ProjectActionExecutor, action ProjectAction) error {
	if executor == nil {
		return errors.New("project action: dependency evidence executor unavailable")
	}
	_, payload, err := loadProjectActionDecision(ctx, store, action)
	if err != nil {
		return err
	}
	return checkFrozenActionDependencies(ctx, store, executor, action, payload.DependsOn)
}

func checkFrozenActionDependencies(ctx context.Context, store *TaskStore, executor ProjectActionExecutor, action ProjectAction, deps []string) error {
	for _, raw := range deps {
		dep := strings.TrimSpace(raw)
		if dep == "" || dep == action.ActionID {
			return fmt.Errorf("dependency %q is not a distinct earlier action", raw)
		}
		rec, err := store.ProjectRecovery().GetResponsibility(ctx, dep)
		if err != nil {
			return fmt.Errorf("dependency %s has no responsibility record: %w", dep, err)
		}
		if rec.RootID != action.RootID || rec.ProjectID != action.ProjectID {
			return fmt.Errorf("dependency %s belongs to another project/root", dep)
		}
		ev, err := lookupProjectActionEvidence(ctx, executor, dep)
		if err != nil {
			return fmt.Errorf("dependency %s evidence: %w", dep, err)
		}
		if ev.State != ProjectActionExecutionStarted && ev.State != ProjectActionExecutionProcessed {
			return fmt.Errorf("dependency %s state %q is not started", dep, ev.State)
		}
	}
	return nil
}
