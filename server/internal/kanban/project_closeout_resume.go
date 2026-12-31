package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/controlsync/projectref"
)

// Only the local snapshot contains the request body. An approval binds its
// digest and scope, never a second model invocation or a fresh workflow.
type projectCloseoutProposal struct {
	Ref        projectref.ProjectRef
	Owner      string
	Kind       string
	Args       projectCloseoutArgs
	Stamp      string
	Generation int64
	Version    int64
	Decision   string
	// Only new, transaction-backed edits, projection corrections and repairs can prove rollback
	// by the absence of a receipt. Never infer that from a legacy snapshot.
	HasWriteReceipt bool `json:"has_write_receipt,omitempty"`
	RoutineEdit     bool `json:"routine_edit,omitempty"`
	// The model turn can be gone when a deferred approval actually executes.
	BackgroundArchive bool `json:"background_archive,omitempty"`
}

func (p projectCloseoutProposal) actionID() string {
	return DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
		RootID: p.Ref.RootID, ProjectID: p.Ref.ProjectID, ContextKey: ProjectTaskContextKey(p.Args.TaskID),
		DecisionID: p.Decision, ActionSeq: *p.Args.ActionSeq,
	})
}
func isCloseoutScope(scope string) bool {
	switch scope {
	case "disposition", "record_acceptance", "complete_task", "archive_task", "request_repair", "control_node", "review", "schedule_check", "control_run", "manage":
		return true
	}
	return false
}
func isProjectCloseoutAction(action string) bool {
	scope, ok := strings.CutPrefix(action, "project.")
	return ok && isCloseoutScope(scope)
}

func (snap projectActionSnapshot) closeoutApproval(i ProjectActionIntent) TaskApprovalRequest {
	var p projectCloseoutProposal
	if err := json.Unmarshal([]byte(snap.Payload), &p); err != nil {
		return TaskApprovalRequest{}
	}
	title, detail := "", ""
	switch p.Kind {
	case "manage":
		if p.Args.Management == nil {
			return TaskApprovalRequest{}
		}
		title = "项目管理 " + p.Args.Management.Op
		b, _ := json.Marshal(p.Args.Management)
		detail = string(b) + " " + p.Stamp
	case "control_run":
		title = "调整当前工作流"
		if p.Args.Control == nil {
			return TaskApprovalRequest{}
		}
		b, _ := json.Marshal(p.Args.Control)
		detail = string(b)
	case "review":
		title = "独立只读复核"
		if p.Args.RetryOf != "" {
			title += "（重试 " + p.Args.RetryOf + "）"
		}
		if v := p.Args.Reviewer; v != nil {
			detail = v.Agent + " " + v.Model + " " + v.Effort + " " + projectReviewLabel(p.Stamp)
		}
	case "schedule_check":
		title = "单次定时检查"
		detail = p.Args.At + " " + p.Args.Reason
	case "disposition":
		title = "负责人处置"
		b, _ := json.Marshal(p.Args.Disposition)
		detail = string(b)
	case "record_acceptance":
		title = "登记验收产物"
		if d := p.Args.OwnerDecision; d != nil {
			title = "负责人裁决 " + d.Outcome
			b, _ := json.Marshal(d)
			detail = p.Stamp + " " + string(b)
		}
		for _, item := range p.Args.Items {
			detail += fmt.Sprintf("\n%s %s %s", item.NodeID, item.Text, item.EvidenceRef)
		}
	case "complete_task":
		title = "完成任务"
		detail = p.Args.Summary
	case "archive_task":
		title = "归档已结束的任务"
	case "control_node":
		title = "项目节点操作"
		detail += "\n" + p.Args.Operation + " " + p.Args.NodeRunID + "\n" + p.Args.Instruction
	case "request_repair":
		title = "在原 Run 返修"
		detail = p.Args.NodeRunID + " " + p.Args.Instruction
	}
	req := snap.baseApproval(i)
	req.ActionKind = "project." + p.Kind
	req.Summary = "批准" + title + " · " + i.TaskID
	req.Reason = strings.TrimSpace(p.Args.RunID + " " + detail)
	return req
}

func (r *projectActionResume) readCloseout(ctx context.Context) (projectCloseoutProposal, error) {
	var p projectCloseoutProposal
	a, err := r.readApproval(ctx)
	if err != nil {
		return p, err
	}
	r.ask = a
	snap, err := loadProjectActionSnapshot(ctx, r.store, a.DecisionID)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(snap.Payload), &p); err != nil {
		return p, err
	}
	if err := normalizeProjectCloseout(p.Kind, &p.Args); err != nil {
		return p, err
	}
	if p.Decision == "" || p.Owner == "" || p.Decision != snap.DecisionID || p.Version != snap.ExpectedVersion ||
		p.Ref.RootID != a.RootID || p.Args.TaskID != a.TaskID || "project."+p.Kind != a.ActionKind ||
		a.DecisionID != ProjectActionIntentRequestID(p.actionID()) {
		return p, ErrPendingAskDecisionConflict
	}
	i, found, err := NewProjectOwnership(r.store, p.Ref.NodeID, nil).ProjectActionIntent(ctx, a.DecisionID)
	if err != nil {
		return p, err
	}
	if p.Kind == "disposition" && i.PilotExpiresNS >= 0 {
		return p, ErrProjectActionNotAuthorized
	}
	if !found || i.ActorID != a.UserID || i.RequestID != a.DecisionID || i.ActionID != p.actionID() ||
		i.TaskID != a.TaskID || i.ActionSeq != *p.Args.ActionSeq || i.Scope != p.Kind ||
		i.CutoverGeneration != p.Generation || i.GraphDigest != projectPayloadHash(snap.Payload) ||
		i.RootID != p.Ref.RootID || i.NodeID != p.Ref.NodeID || i.RootInstance != p.Ref.RootInstance ||
		i.ProjectID != p.Ref.ProjectID || i.Revision != p.Ref.Revision {
		return p, fmt.Errorf("%w: approval intent mismatch", ErrProjectActionSubmitConflict)
	}
	original := pendingAskCreateFromTaskApproval(snap.approval(i), a.ID, a.UserID, time.Now(), nil, 0)
	if _, err := pendingAskDecisionReplay(a, original); err != nil {
		return p, err
	}
	r.snap = snap
	r.intent = i
	return p, nil
}

type projectCompletionClaimKey struct{}
type projectCompletionClaim struct{ id, token string }

func (r *projectActionResume) resumeCloseout(ctx context.Context, releaseApproval func()) (ProjectActionSubmitResult, error) {
	var zero ProjectActionSubmitResult
	p, err := r.readCloseout(ctx)
	if err != nil {
		return zero, err
	}
	a := p.Args
	if a.Disposition.forced() && (r.ask.DecidedBy != PendingAskActorController || !ProjectDecisionActorValid(r.ask)) {
		return zero, ErrProjectActionNotAuthorized
	}
	if (a.Management != nil || a.DirectReply || a.RetryOf != "" || a.Disposition.cancels()) && r.ask.DecidedBy != PendingAskActorUser {
		return zero, ErrProjectActionNotAuthorized
	}
	result := ProjectActionSubmitResult{ActionID: p.actionID(), RunID: a.RunID, Recorded: true, Processed: true, State: ProjectActionSubmitProcessed}
	// Inspect the existing effect before checking a live pilot. Archiving
	// releases it, and repair changes the generation of the targeted row.
	tx, err := r.store.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	prior, found, err := loadCutoverClaimTx(ctx, tx, r.ask.RootID, a.TaskID, result.ActionID)
	tx.Rollback()
	if err != nil {
		return zero, err
	}
	if found {
		if prior.State != ProjectCutoverClaimResolved {
			if err := r.recoverCloseoutClaim(ctx, p, prior); err != nil {
				return zero, err
			}
			return result, nil
		}
		if prior.RunID != a.RunID ||
			prior.Side != ProjectCutoverSideProject || prior.Generation != p.Generation ||
			prior.EvidenceJSON != r.snap.Payload {
			return zero, ErrProjectActionSubmitUnknown
		}
		return result, nil
	}
	if r.ask.Status != PendingAskStatusExecuting {
		return zero, ErrProjectActionSubmitUnknown
	}
	state, err := r.checkCloseoutTarget(ctx, p)
	if err != nil {
		return zero, err
	}
	if p.Kind == "complete_task" {
		ctx = context.WithValue(ctx, projectCompletionClaimKey{}, projectCompletionClaim{r.ask.ID, r.ask.ExecutionClaimToken})
	}
	ctx = context.WithValue(ctx, dispositionAskKey{}, r.ask.ID)
	ctx, err = bindReviewFence(ctx, r.store, p)
	if err != nil {
		return zero, err
	}
	if err := checkManagementPlan(ctx, r.store, p); err != nil {
		return zero, err
	}
	task, run, stamp, err := checkProjectCloseout(ctx, r.svc, r.store, p.Ref.RootID, p.Kind, a)
	if err != nil {
		return zero, err
	}
	if p.Kind == "review" {
		if err := validateReviewResume(ctx, r.svc, p, stamp); err != nil {
			return zero, err
		}
	} else if stamp != p.Stamp {
		return zero, fmt.Errorf("%w: changed run evidence or attempt", ErrProjectActionSubmitConflict)
	}
	if m := a.Management; m != nil && (m.Op == "merge" || m.Op == "reclaim") {
		release, err := lockProjectIntegration(ctx, r.svc, r.store, task, run, m.Op, p.Stamp)
		if err != nil {
			return zero, err
		}
		defer release()
	}
	ctx, err = withVerifiedReviewMissing(ctx, r.svc, r.store, task, run, a.RepairSource)
	if err != nil {
		return zero, err
	}
	own := NewProjectOwnership(r.store, p.Ref.NodeID, nil)
	req := ProjectDecisionWrite{DecisionID: p.Decision, RequestID: p.Decision + ":decision", ExpectedVersion: p.Version, Kind: "project_" + p.Kind, PayloadJSON: r.snap.Payload}
	if r.intent.PilotExpiresNS < 0 {
		_, err = own.appendProjectDecision(ctx, p.Ref, req)
	} else {
		base, e := own.ProjectDecisionVersion(ctx, p.Ref.ProjectID)
		if e != nil {
			return zero, e
		}
		if base != p.Version && !own.OnlyApprovedTaskActions(ctx, p.Ref, p.Owner, p.Args.TaskID, p.Version, base) {
			return zero, ErrProjectDecisionVersionConflict
		}
		req.ExpectedVersion = base
		var dec ProjectDecision
		dec, err = own.WriteProjectDecision(ctx, p.Ref, req)
		if err == nil {
			current, e := own.ProjectDecisionVersion(ctx, p.Ref.ProjectID)
			if e != nil {
				return zero, e
			}
			if current != dec.Version || dec.Version != base+1 {
				return zero, ErrProjectDecisionVersionConflict
			}
		}
	}
	if err != nil {
		return zero, err
	}
	if err := own.RecordAuthorizedAction(ctx, p.Ref, ProjectAuthorizedAction{ActionID: result.ActionID, Scope: p.Kind}); err != nil {
		return zero, err
	}
	authorized, err := projectActionAuthorized(ctx, r.store, p.Ref, result.ActionID, p.Kind)
	if err != nil {
		return zero, err
	}
	if !authorized {
		return zero, ErrProjectActionNotAuthorized
	}
	claim, effect, err := claimCutoverExecution(ctx, r.store, state, ProjectCutoverSideProject, p.Decision, *a.ActionSeq)
	if err != nil {
		return zero, err
	}
	if effect != result.ActionID {
		return zero, fmt.Errorf("%w: effect binding mismatch", ErrProjectActionSubmitConflict)
	}
	if claim.Replayed {
		if claim.State != ProjectCutoverClaimResolved || claim.RunID != a.RunID || claim.EvidenceJSON != r.snap.Payload {
			return zero, ErrProjectActionSubmitUnknown
		}
		return result, nil
	}
	switch p.Kind {
	case "manage", "disposition", "archive_task", "request_repair", "record_acceptance":
		ctx = context.WithValue(ctx, projectEffectKey{}, r.effect(p))
	}
	if p.Kind == "control_run" && p.HasWriteReceipt || p.Kind == "control_node" && (a.Operation == "resume" || a.Operation == "reconcile") {
		ctx = context.WithValue(ctx, projectEffectKey{}, r.effect(p))
	}
	switch p.Kind {
	case "disposition":
		err = r.applyDisposition(ctx, p, task)
	case "manage":
		// The claim is durable. A sandbox reads only an immutable snapshot;
		// do not block unrelated decisions while the test process runs.
		if a.Management.Op == "verify" {
			releaseApproval()
		}
		err = r.applyManagement(ctx, p, task, run)
	case "control_run":
		err = r.applyRunControl(ctx, p, task, run)
	case "review", "schedule_check":
		err = r.applyProjectExtra(ctx, p, task, run)
	case "control_node":
		err = r.applyProjectNodeControl(ctx, p, task, run)
	case "record_acceptance":
		if d := a.OwnerDecision; d != nil && d.Outcome != "complete" {
			err = r.store.appendOwnerHold(ctx, task.ID, a.RunID)
		} else {
			_, err = r.store.ReplaceAcceptanceItems(ctx, task.ID, a.RunID, a.Items)
		}
	case "request_repair":
		if a.RepairSource != nil {
			ctx = context.WithValue(ctx, projectRepairSourceKey{}, *a.RepairSource)
		}
		_, err = r.svc.requestProjectRepair(ctx, task.RootID, task.ID, run.ID, a.NodeRunID, a.Instruction)
	case "complete_task":
		if err = r.prepareProjectCompletion(ctx, p, task, run); err != nil {
			break
		}
		if run == nil {
			err = r.svc.completeReviewedDirectTask(ctx, r.store, p)
		} else {
			err = r.svc.applyCompleteTask(ctx, r.store, task, RouterDecision{ID: p.Decision, RootID: task.RootID, TaskID: task.ID}, RouterAction{Kind: RouterActionComplete, RunID: a.RunID, Summary: a.Summary})
		}
		if err == nil {
			var latest Task
			latest, err = r.store.GetTask(ctx, task.ID)
			if err == nil && latest.Status != StatusSuccess {
				err = errors.New("completion blocked during execution")
			}
		}
	case "archive_task":
		_, err = r.svc.ArchiveTask(ctx, ArchiveTaskInput{RootID: task.RootID, TaskID: task.ID, Archived: true})
	}
	if err != nil {
		return zero, errors.Join(ErrProjectActionSubmitUnknown, settleCutoverUnknownWithError(ctx, r.store, state, effect, ProjectCutoverSideProject, err))
	}
	if err := settleCutoverExecution(ctx, r.store, state, effect, ProjectCutoverSideProject, ProjectCutoverOutcomeResolved, r.snap.Payload, a.RunID); err != nil {
		return zero, errors.Join(ErrProjectActionSubmitUnknown, err)
	}
	return result, nil
}

func (r *projectActionResume) checkCloseoutTarget(ctx context.Context, p projectCloseoutProposal) (ProjectCutoverState, error) {
	var zero ProjectCutoverState
	pilot := r.svc.taskPilot(r.ask.RootID, r.ask.TaskID)
	if pilot == nil || pilot.ActorID != r.ask.UserID || pilot.CutoverGeneration != p.Generation {
		return zero, ErrProjectActionNotAuthorized
	}
	state, err := r.store.ProjectCutover().ResolveTask(ctx, p.Ref.RootID, p.Args.TaskID)
	if err != nil {
		return zero, err
	}
	main, err := r.store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return zero, err
	}
	if !r.svc.projectIntentRevisionMatches(ctx, main, pilot, r.intent.PilotExpiresNS) {
		return zero, ErrProjectActionNotAuthorized
	}
	if main.Ref != p.Ref || main.OwnerID != p.Owner {
		return zero, ErrProjectCutoverTargetMismatch
	}
	if err := verifyStoredProjectBinding(ctx, r.store, p.Ref, p.Owner, p.Args.TaskID); err != nil {
		return zero, err
	}
	revoked, err := projectActionRevoked(ctx, r.store, p.Ref, p.actionID())
	if err != nil {
		return zero, err
	}
	if revoked {
		return zero, ErrProjectActionSubmitRevoked
	}
	return validateProjectDialogActionTarget(ctx, r.store, r.svc, pilot, main, p.Args.TaskID)
}
