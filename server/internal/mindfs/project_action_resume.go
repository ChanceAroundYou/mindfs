package mindfs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

type projectActionResume struct {
	svc       *Service
	store     *TaskStore
	ask       PendingAsk
	snap      projectActionSnapshot
	payload   projectActionDecisionPayload
	action    ProjectAction
	req       ProjectActionSubmitRequest
	intent    ProjectActionIntent
	preflight bool
}

// ResumeApprovedProjectAction 只消费既有审批执行认领，不创建或续用模型回合。
func (s *Service) ResumeApprovedProjectAction(ctx context.Context, ask PendingAsk) (ProjectActionSubmitResult, error) {
	var zero ProjectActionSubmitResult
	if s == nil || ask.RootID == "" || ask.ID == "" {
		return zero, ErrPendingAskInvalid
	}
	store, err := s.taskStore(ask.RootID)
	if err != nil {
		return zero, err
	}
	unlock := sync.OnceFunc(lockProjectApproval(ask.RootID))
	defer unlock()
	r := projectActionResume{svc: s, store: store, ask: ask}
	if isProjectCloseoutAction(ask.ActionKind) {
		return r.resumeCloseout(ctx, unlock)
	}
	if err := r.load(ctx); err != nil {
		return zero, err
	}
	executor, err := newProjectRunflowActionExecutor(s, store, ask.RootID)
	if err != nil {
		return zero, err
	}
	sub := NewProjectActionSubmitter(store, executor)
	// 已登记、已结束或中断的领取只允许查证。证据缺失也不重新派发。
	prior, err := sub.Inspect(ctx, r.action.ActionID)
	if err != nil && !errors.Is(err, ErrProjectRecoveryNotFound) {
		return zero, fmt.Errorf("%w: %w", ErrProjectActionSubmitUnknown, err)
	}
	if err == nil || r.ask.Status != PendingAskStatusExecuting {
		if !prior.Started {
			return zero, fmt.Errorf("%w: no original run evidence", ErrProjectActionSubmitUnknown)
		}
		return r.verifyResult(ctx, prior)
	}
	pilot := s.taskPilot(ask.RootID, ask.TaskID)
	if err := r.checkTarget(ctx, pilot); err != nil {
		return zero, err
	}
	if err := r.freeze(ctx, executor); err != nil {
		return zero, err
	}
	return r.submit(ctx, sub, executor, pilot)
}

func (r *projectActionResume) submit(ctx context.Context, sub *ProjectActionSubmitter, executor ProjectActionExecutor, pilot *ProjectDialogActionPilot) (ProjectActionSubmitResult, error) {
	var zero ProjectActionSubmitResult
	store, ask := r.store, r.ask
	gate := ProjectActionSubmitGate{
		Authorize: func(ctx context.Context, a ProjectAction) error {
			if err := r.checkTarget(ctx, pilot); err != nil {
				return err
			}
			if err := r.checkDecision(ctx); err != nil {
				return err
			}
			ok, err := projectActionAuthorized(ctx, store, r.payload.Ref, a.ActionID, projectActionScopeStartWorkflow)
			if err != nil {
				return err
			}
			if !ok {
				return ErrProjectActionNotAuthorized
			}
			return nil
		},
		Dependencies: func(ctx context.Context, a ProjectAction) error {
			task, err := store.GetTask(ctx, a.TaskID)
			if err != nil {
				return err
			}
			if err := checkProjectTaskDependenciesReady(ctx, store, task); err != nil {
				return fmt.Errorf("%w: %w", ErrProjectActionSubmitDependency, err)
			}
			return checkProjectActionDependencies(ctx, store, executor, a)
		},
		Revoked: func(ctx context.Context, a ProjectAction) (bool, error) {
			return projectActionRevoked(ctx, store, r.payload.Ref, a.ActionID)
		},
	}
	result, err := sub.Submit(ctx, r.req, ProjectActionSubmitOptions{Gate: gate, Claimer: "project-approval:" + ask.ID})
	if err != nil {
		return zero, err
	}
	return r.verifyResult(ctx, result)
}

func (r *projectActionResume) readApproval(ctx context.Context) (PendingAsk, error) {
	a, err := NewPendingAskStore(r.store.db).GetPendingAsk(ctx, r.ask.ID)
	if err != nil {
		return PendingAsk{}, err
	}
	if r.preflight {
		if a.Status != PendingAskStatusApproved || a.ExecutionClaimToken != "" || a.ExecutionClaimedBy != "" || a.ExecutionClaimedAt != nil || a.ExpiresAt == nil || !a.ExpiresAt.After(time.Now()) {
			return PendingAsk{}, ErrPendingAskNotOpen
		}
	} else if a.Status != PendingAskStatusExecuting && a.Status != PendingAskStatusExecutionUnknown && a.Status != PendingAskStatusExecuted {
		return PendingAsk{}, ErrPendingAskNotOpen
	}
	if !r.preflight && (a.ExecutionClaimToken == "" ||
		a.ExecutionClaimToken != r.ask.ExecutionClaimToken ||
		a.ExecutionClaimedBy == "" ||
		a.ExecutionClaimedBy != r.ask.ExecutionClaimedBy ||
		a.ExecutionClaimedAt == nil) {
		return PendingAsk{}, ErrPendingAskClaimMismatch
	}
	if a.UserID == "" ||
		a.DecidedUserID != a.UserID ||
		!ProjectDecisionActorValid(a) ||
		a.DecidedAt == nil ||
		a.UserID != r.ask.UserID ||
		a.RootID != r.ask.RootID {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	if user := r.svc.ApprovalUser(); user != "" && user != a.UserID {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	if (a.ActionKind != PendingAskActionProjectStartWorkflow && !isProjectCloseoutAction(a.ActionKind)) ||
		a.ActionKind != r.ask.ActionKind ||
		a.TaskID != r.ask.TaskID ||
		a.DecisionID != r.ask.DecisionID ||
		!pendingAskMapEqual(a.ActionPayload, r.ask.ActionPayload) ||
		!pendingAskMapEqual(a.ActionPrecondition, r.ask.ActionPrecondition) ||
		!pendingAskMapEqual(a.ActionTarget, r.ask.ActionTarget) {
		return PendingAsk{}, ErrPendingAskDecisionConflict
	}
	return a, nil
}

func (r *projectActionResume) load(ctx context.Context) error {
	a, err := r.readApproval(ctx)
	if err != nil {
		return err
	}
	r.ask = a
	snap, err := loadProjectActionSnapshot(ctx, r.store, a.DecisionID)
	if err != nil {
		return err
	}
	r.snap = snap
	p, err := decodeProjectActionPayload(snap.Payload)
	if err != nil {
		return err
	}
	r.payload = p
	r.req = ProjectActionSubmitRequest{
		RootID:            p.RootID,
		ProjectID:         p.ProjectID,
		TaskID:            p.TaskID,
		ContextKey:        p.ContextKey,
		ActionSeq:         p.ActionSeq,
		DecisionID:        snap.DecisionID,
		GraphDigest:       p.GraphDigest,
		ExpectedVersion:   snap.ExpectedVersion + 1,
		BindingGeneration: p.BindingGeneration,
	}
	action, _, err := normalizeProjectActionSubmitRequest(r.req)
	if err != nil {
		return err
	}
	r.action = action
	if err := validateProjectActionPayload(p, action); err != nil {
		return err
	}
	if p.ContextKey != ProjectMainContextKey ||
		p.RootID != a.RootID ||
		p.TaskID != a.TaskID ||
		a.DecisionID != ProjectActionIntentRequestID(action.ActionID) {
		return ErrPendingAskDecisionConflict
	}
	i, ok, err := NewProjectOwnership(r.store, p.Ref.NodeID, nil).ProjectActionIntent(ctx, a.DecisionID)
	if err != nil {
		return err
	}
	if !ok ||
		i.RequestID != a.DecisionID ||
		i.ActionID != action.ActionID ||
		i.ActorID != a.UserID ||
		i.Scope != projectActionScopeStartWorkflow ||
		i.TaskID != p.TaskID ||
		i.ActionSeq != p.ActionSeq ||
		i.GraphDigest != p.GraphDigest ||
		i.RootID != p.RootID ||
		i.ProjectID != p.ProjectID ||
		i.NodeID != p.Ref.NodeID ||
		i.Revision != p.Ref.Revision ||
		i.RootInstance != p.Ref.RootInstance {
		return ErrProjectActionSubmitConflict
	}
	original := pendingAskCreateFromTaskApproval(snap.approval(i), a.ID, a.UserID, time.Now(), nil, 0)
	if _, err := pendingAskDecisionReplay(a, original); err != nil {
		return err
	}
	r.intent = i
	return nil
}

func (r *projectActionResume) checkTarget(ctx context.Context, pilot *ProjectDialogActionPilot) error {
	a, err := r.readApproval(ctx)
	if err != nil {
		return err
	}
	if a.Status != PendingAskStatusExecuting && !(r.preflight && a.Status == PendingAskStatusApproved) {
		return ErrPendingAskNotOpen
	}
	if pilot == nil || pilot.ActorID != a.UserID || pilot.CutoverGeneration != r.intent.CutoverGeneration {
		return ErrProjectActionNotAuthorized
	}
	p := r.payload
	task, err := r.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return err
	}
	if task.RootID != a.RootID || task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return ErrProjectActionSubmitRevoked
	}
	if err := checkProjectTaskEditRevision(ctx, r.store, p.TaskID, p.EditRevision); err != nil {
		return err
	}
	state, err := r.store.ProjectCutover().ResolveTask(ctx, a.RootID, a.TaskID)
	if err != nil {
		return err
	}
	main, err := r.store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return err
	}
	if !r.svc.projectIntentRevisionMatches(ctx, main, pilot, r.intent.PilotExpiresNS) {
		return ErrProjectActionNotAuthorized
	}
	if main.Ref != p.Ref || main.OwnerID != p.OwnerID {
		return ErrProjectCutoverTargetMismatch
	}
	if _, err := validateProjectDialogActionTarget(ctx, r.store, r.svc, pilot, main, p.TaskID); err != nil {
		return err
	}
	if err := verifyStoredProjectBinding(ctx, r.store, p.Ref, p.OwnerID, p.TaskID); err != nil {
		return err
	}
	revoked, err := projectActionRevoked(ctx, r.store, p.Ref, r.action.ActionID)
	if err != nil {
		return err
	}
	if revoked {
		return ErrProjectActionSubmitRevoked
	}
	return nil
}

func (r *projectActionResume) checkDecision(ctx context.Context) error {
	dec, _, err := loadProjectActionDecision(ctx, r.store, r.action)
	if err != nil {
		return err
	}
	if dec.RequestID != r.snap.DecisionID+":decision" || dec.PayloadJSON != r.snap.Payload {
		return ErrProjectActionSubmitConflict
	}
	if r.intent.PilotExpiresNS >= 0 {
		version, err := NewProjectOwnership(r.store, r.payload.Ref.NodeID, nil).ProjectDecisionVersion(ctx, r.payload.ProjectID)
		if err != nil {
			return err
		}
		if version != dec.Version {
			return ErrProjectDecisionVersionConflict
		}
	}
	return nil
}

func (r *projectActionResume) freeze(ctx context.Context, exec ProjectActionExecutor) error {
	own := NewProjectOwnership(r.store, r.payload.Ref.NodeID, nil)
	if err := checkProjectTaskEditRevision(ctx, r.store, r.payload.TaskID, r.payload.EditRevision); err != nil {
		return err
	}
	if err := checkFrozenActionDependencies(ctx, r.store, exec, r.action, r.payload.DependsOn); err != nil {
		return fmt.Errorf("%w: %w", ErrProjectActionSubmitDependency, err)
	}
	snap := r.snap
	req := ProjectDecisionWrite{DecisionID: snap.DecisionID, RequestID: snap.DecisionID + ":decision", ExpectedVersion: snap.ExpectedVersion, Kind: projectActionDecisionKind, PayloadJSON: snap.Payload}
	var dec ProjectDecision
	var err error
	if r.intent.PilotExpiresNS < 0 {
		dec, err = own.appendProjectDecision(ctx, r.payload.Ref, req)
	} else {
		version, e := own.ProjectDecisionVersion(ctx, r.payload.ProjectID)
		if e != nil {
			return e
		}
		if snap.ExpectedVersion != version && !own.OnlyApprovedTaskActions(ctx, r.payload.Ref, r.payload.OwnerID, r.payload.TaskID, snap.ExpectedVersion, version) {
			return ErrProjectDecisionVersionConflict
		}
		req.ExpectedVersion = version
		dec, err = own.WriteProjectDecision(ctx, r.payload.Ref, req)
	}
	if err != nil {
		return err
	}
	if err := r.setLaunchVersion(dec.Version); err != nil {
		return err
	}
	if err := r.checkDecision(ctx); err != nil {
		return err
	}
	return own.RecordAuthorizedAction(ctx, r.payload.Ref, ProjectAuthorizedAction{ActionID: r.action.ActionID, Scope: projectActionScopeStartWorkflow})
}

func (r *projectActionResume) verifyResult(ctx context.Context, result ProjectActionSubmitResult) (ProjectActionSubmitResult, error) {
	var zero ProjectActionSubmitResult
	if result.ActionID != r.action.ActionID || !result.Started || result.RunID != routeLaunchRunID(r.action.ActionID, 0) {
		return zero, fmt.Errorf("%w: missing start", ErrProjectActionSubmitUnknown)
	}
	// A sibling task may have been approved first. Recover this launch's
	// actual decision version from the immutable request, never from today's head.
	prior, found, err := loadProjectDecisionByID(ctx, r.store, r.payload.ProjectID, r.snap.DecisionID)
	if err != nil || !found || prior.RequestID != r.snap.DecisionID+":decision" || prior.Version <= r.snap.ExpectedVersion || r.setLaunchVersion(prior.Version) != nil {
		return zero, fmt.Errorf("%w: missing launch decision", ErrProjectActionSubmitUnknown)
	}
	dec, _, err := loadProjectActionDecision(ctx, r.store, r.action)
	if err != nil || dec.PayloadJSON != r.snap.Payload {
		return zero, fmt.Errorf("%w: decision evidence mismatch", ErrProjectActionSubmitUnknown)
	}
	run, err := r.store.RunflowByID(ctx, result.RunID)
	if err != nil || run.TaskID != r.action.TaskID || run.GraphHash != r.action.GraphDigest || WorkflowGraphHash(run.Graph) != run.GraphHash {
		return zero, fmt.Errorf("%w: run evidence mismatch", ErrProjectActionSubmitUnknown)
	}
	return result, nil
}
