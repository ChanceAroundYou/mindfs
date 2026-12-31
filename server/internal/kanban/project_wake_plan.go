package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Observation, inbox insertion and consumption use the same eligibility and
// approval checks. A pending card can have both an error and an applied plan.
func projectTaskWakeFact(ctx context.Context, q messageQueueExecer, root, task, runID string, generation int64, actor, cursor, reason string) (projectRunFact, error) {
	if runID != "" {
		return projectRunWakeFact(ctx, q, root, task, runID, generation)
	}
	var none projectRunFact
	var title, lastError string
	err := q.QueryRowContext(ctx, `SELECT t.name,t.last_error FROM tasks t
 WHERE t.root_id=? AND t.id=? AND t.status='pending' AND t.started_at='' AND t.archived_at=''
 AND NOT EXISTS (SELECT 1 FROM pending_asks WHERE task_id=t.id AND status='pending' AND kind='question')
 AND NOT EXISTS (SELECT 1 FROM message_queue WHERE task_id=t.id AND target_kind='router'
   AND json_valid(payload_json) AND json_extract(payload_json,'$.deferred')=1)
 AND NOT EXISTS (SELECT 1 FROM task_events e WHERE e.task_id=t.id AND e.type='task_created' AND json_valid(e.payload_json)
   AND json_extract(e.payload_json,'$.dispatch_intent.start_immediately')=0
   AND NOT EXISTS (SELECT 1 FROM project_task_cutover_claims c WHERE c.root_id=t.root_id AND c.task_id=t.id AND c.state='resolved'
     AND c.effect_id='task-instruction:'||json_extract(e.payload_json,'$.dispatch_intent.initial_message_id')))`, root, task).Scan(&title, &lastError)
	if errors.Is(err, sql.ErrNoRows) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	run, err := projectBoundRunFrom(ctx, q, task)
	if errors.Is(err, ErrProjectCutoverTargetMismatch) || errors.Is(err, sql.ErrNoRows) {
		return none, nil
	}
	if err != nil || run != nil {
		return none, err
	}
	if stop, err := projectFollowthroughStop(ctx, q, task); err != nil || stop != "" {
		return none, err
	}
	route, ok, err := loadCutoverRecordTx(ctx, q, root, task)
	if err != nil || !ok || route.phase != ProjectCutoverPhaseActive || route.owner != ProjectCutoverSideProject || route.generation != generation || route.binding.TaskID != task {
		return none, err
	}
	b := route.binding
	current, ok, err := lookupProjectContext(ctx, q, root, b.ProjectID, b.ContextKey)
	if err != nil || !ok || current != b {
		return none, err
	}
	plan, err := projectPlanWakeFact(ctx, q, b, title, generation)
	if err != nil {
		return none, err
	}
	// A different account's approval cannot authorize a plan reminder.
	// An independent task error has no plan payload or approval dependency.
	if plan.actor != "" && plan.actor != actor {
		plan = none
	}
	return projectIdleNotice(plan, lastError, generation, cursor, reason), nil
}

func projectPlanWakeFact(ctx context.Context, q messageQueueExecer, b ProjectContext, title string, generation int64) (projectRunFact, error) {
	var none projectRunFact
	if ok, err := projectExecTablePresent(ctx, q, "project_task_edit_state"); err != nil || !ok {
		return none, err
	}
	plan, err := projectTaskEditStateFrom(ctx, q, b.RootID, b.TaskID)
	if err != nil || plan.Revision <= 0 {
		return none, err
	}
	action, actor, err := projectPlanUpdateReceipt(ctx, q, b, plan, title, generation)
	if err != nil || action == "" {
		return none, err
	}

	return projectPlanNotice(ctx, q, b, plan, action, actor, generation)
}

// Collapse partial progress. If all dependencies already succeeded before
// the first sweep, the update and readiness share a single wake.
func projectPlanNotice(ctx context.Context, q messageQueueExecer, b ProjectContext, plan projectTaskEditState, action, actor string, generation int64) (projectRunFact, error) {
	var none projectRunFact
	root, task := b.RootID, b.TaskID
	version := func(reason string) string {
		return projectPayloadHash(fmt.Sprintf("plan\x00%s\x00%s\x00%d\x00%s", actor, action, plan.Revision, reason))
	}
	reason := "plan_updated"
	change := version(reason)
	if len(plan.DependsOn) > 0 {
		deps, _ := json.Marshal(plan.DependsOn)
		var bound, complete int
		// Read readiness and the latest committed reopen together. The event
		// ID survives a whole blocked interval between two sweeps. Legacy
		// reopen events without a recorded destination keep the old cursor.
		var reopened string
		err := q.QueryRowContext(ctx, `WITH deps AS (SELECT DISTINCT t.id,t.status
 FROM json_each(?) d JOIN tasks t ON t.id=d.value AND t.root_id=?
 JOIN project_task_routes r ON r.root_id=t.root_id AND r.task_id=t.id AND r.project_id=? AND r.owner_side='project' AND r.phase='active'
 WHERE t.id<>?)
 SELECT count(*),count(*) FILTER (WHERE status='success'),
 COALESCE((SELECT e.id FROM task_events e WHERE e.task_id IN (SELECT id FROM deps) AND e.type='reopened'
 AND e.rowid>(SELECT rowid FROM task_events WHERE id=? AND task_id=? AND type='project_management')
 AND json_valid(e.payload_json) AND json_extract(e.payload_json,'$.from') IN ('success','cancelled')
 AND json_extract(e.payload_json,'$.to')='pending' ORDER BY e.rowid DESC LIMIT 1),'')
 FROM deps`, string(deps), root, b.ProjectID, task, "management:"+action, task).Scan(&bound, &complete, &reopened)
		if err != nil || bound != len(plan.DependsOn) {
			return none, err
		}
		ready := version("dependencies_ready")
		if complete == bound {
			reason = "dependencies_ready"
			change = ready
			if reopened != "" {
				change += ":" + reopened
			}
		} else {
			// Readiness includes the plan only if that item survived consumption.
			// A skipped or trimmed readiness must leave the approval visible.
			var delivered bool
			err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_wait_wakeups q
 LEFT JOIN project_waits w ON w.wait_id=q.wait_id
 WHERE q.root_id=? AND q.project_id=? AND q.source_kind='task_change' AND q.source_id=?
 AND q.status='done' AND (q.change_version=? OR q.change_version GLOB ?)
 AND (`+projectWakeAcknowledgedSQL+`)=q.change_version)`, root, b.ProjectID, task, ready, ready+":*").Scan(&delivered)
			if err != nil || delivered {
				return none, err
			}
		}
	}
	return projectRunFact{generation: generation, actor: actor, reason: reason,
		summary: fmt.Sprintf("plan_revision=%d 核实当前计划、前置状态和原指令，不自动开工", plan.Revision),
		version: change}, nil
}

// Match the atomic management receipt to the current plan, not the newest
// proposal on the card. An unrelated operation must not mask this update.
func projectPlanUpdateReceipt(ctx context.Context, q messageQueueExecer, b ProjectContext, plan projectTaskEditState, title string, generation int64) (string, string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='project_management'
 AND json_valid(payload_json) AND json_extract(payload_json,'$.op')='update' AND json_extract(payload_json,'$.run_id')=''
 AND id='management:'||json_extract(payload_json,'$.action_id') AND json_extract(payload_json,'$.result.revision')=? ORDER BY rowid DESC LIMIT 1`, b.TaskID, plan.Revision).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var receipt struct {
		Action string `json:"action_id"`
		Result struct {
			Title string
			projectTaskEditState
		}
	}
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Action == "" || receipt.Result.Title != title ||
		receipt.Result.Goal != plan.Goal || receipt.Result.Priority != plan.Priority || receipt.Result.Revision != plan.Revision ||
		!slices.Equal(receipt.Result.Acceptance, plan.Acceptance) || !slices.Equal(receipt.Result.DependsOn, plan.DependsOn) {
		return "", "", nil
	}

	return projectPlanApproval(ctx, q, b, receipt.Action, generation)
}

// Verify the user, proposal, resolved execution claim and the effect written
// with the edit. A pending or unknown execution must not be interpreted here.
func projectPlanApproval(ctx context.Context, q messageQueueExecer, b ProjectContext, action string, generation int64) (string, string, error) {
	request := ProjectActionIntentRequestID(action)
	a, err := scanPendingAsk(q.QueryRowContext(ctx, `SELECT `+pendingAskColumns+` FROM pending_asks
 WHERE decision_id=? AND root_id=? AND task_id=? AND kind='approval' AND action_kind='project.manage'
 AND status='executed' AND decided_by='user' AND user_id=decided_user_id AND user_id<>''`, request, b.RootID, b.TaskID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if a.ExecutedAt == nil || a.DecidedAt == nil || a.ExecutionClaimedAt == nil || a.ExecutionClaimToken == "" || a.ExecutionClaimedBy == "" ||
		a.ExecutionResult["processed"] != true || a.ExecutionResult["run_id"] != "" || a.ExecutionResult["started"] == true {
		return "", "", nil
	}
	if id, ok := a.ExecutionResult["action_id"]; ok && id != action {
		return "", "", nil
	}
	if state, ok := a.ExecutionResult["state"]; ok && state != string(ProjectActionSubmitProcessed) {
		return "", "", nil
	}
	snap, err := loadProjectActionSnapshotFrom(ctx, q, request)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var p projectCloseoutProposal
	if json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Args.ActionSeq == nil || p.actionID() != action || p.Kind != "manage" ||
		p.Args.Management == nil || p.Args.Management.Op != "update" || p.Args.Management.Edit == nil || p.Args.RunID != "" || p.Args.TaskID != b.TaskID ||
		p.Ref != b.Ref || p.Owner != b.OwnerID || p.Generation != generation || p.Decision != snap.DecisionID || p.Version != snap.ExpectedVersion {
		return "", "", nil
	}
	ref, err := loadProjectForwardByRequestID(ctx, q, request)
	if errors.Is(err, ErrProjectRequestNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var req ProjectActionRequest
	if ref.ProjectID != b.ProjectID || ref.RootID != b.RootID || ref.NodeID != b.NodeID || ref.RootInstance != b.RootInstance || ref.Revision != b.Revision ||
		ref.Kind != projectForwardKindActionReq || ref.PayloadHash != projectPayloadHash(ref.PayloadJSON) || json.Unmarshal([]byte(ref.PayloadJSON), &req) != nil || req.RequestID != request ||
		req.TaskID != b.TaskID || req.ActionID != action || req.ActorID != a.UserID || req.Scope != p.Kind || req.CutoverGeneration != generation ||
		req.GraphDigest != projectPayloadHash(snap.Payload) || req.ActionSeq == nil || *req.ActionSeq != *p.Args.ActionSeq {
		return "", "", nil
	}
	original := pendingAskCreateFromTaskApproval(snap.approval(projectActionIntentFromRef(ref, req)), a.ID, a.UserID, *a.DecidedAt, nil, 0)
	if !pendingAskCreateMatches(a, original) {
		return "", "", nil
	}
	claim, ok, err := loadCutoverClaimTx(ctx, q, b.RootID, b.TaskID, action)
	if err != nil || !ok || !sameCutoverClaimIdentity(claim, ProjectCutoverSideProject, generation, projectCutoverBindingDigest(b)) ||
		claim.State != ProjectCutoverClaimResolved || claim.BindingRevision != b.Revision || claim.RunID != "" || claim.EvidenceJSON != snap.Payload {
		return "", "", err
	}
	effect := (&projectActionResume{snap: snap, ask: a}).effect(p).event()
	var verified bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_authorized_actions a
 JOIN project_decisions d ON d.project_id=a.project_id AND d.decision_id=? AND d.kind='project_manage' AND d.payload_json=?
 JOIN task_events e ON e.id=? AND e.task_id=? AND e.type=? AND e.payload_json=?
 WHERE a.project_id=? AND a.node_id=? AND a.root_id=? AND a.root_instance=? AND a.revision=? AND a.action_id=? AND a.scope='manage'
 AND NOT EXISTS(SELECT 1 FROM project_stops s WHERE s.project_id=a.project_id AND s.node_id=a.node_id AND s.root_id=a.root_id AND s.action_id=a.action_id AND s.state='confirmed'))`,
		p.Decision, snap.Payload, effect.ID, b.TaskID, effect.Type, effect.Payload, b.ProjectID, b.NodeID, b.RootID, b.RootInstance, b.Revision, action).Scan(&verified)
	if err != nil || !verified {
		return "", "", err
	}
	return action, a.UserID, nil
}
