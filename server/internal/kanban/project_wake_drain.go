package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Project Router 8b 冻结及归档收尾（G-WTQ）：只按原请求、原任务与代次证据
// 读出原认领并结清，不重调模型、不重投。收到或消费都不算处理，缺证保持阻塞。

type taskWakeDrainWakeup struct {
	rootID, projectID, sessionKey, runID string
	sourceKind, sourceID, changeVersion  string
	reason, status, claimedBy, ownerRef  string
	archived                             bool
}

func loadTaskWakeDrainWakeup(ctx context.Context, q messageQueueExecer,
	wakeupID string) (taskWakeDrainWakeup, bool, error) {
	var w taskWakeDrainWakeup
	err := q.QueryRowContext(ctx, `
SELECT root_id, project_id, session_key, run_id, source_kind, source_id,
       change_version, reason, status, COALESCE(claimed_by,''), owner_ref,
       EXISTS (SELECT 1 FROM tasks t WHERE t.root_id=q.root_id AND t.id=q.source_id AND t.archived_at<>'')
FROM project_wait_wakeups q WHERE wakeup_id = ?
 AND EXISTS (SELECT 1 FROM project_waits w WHERE w.wait_id=q.wait_id AND w.target_json=q.target_json
 AND w.project_id=q.project_id AND w.trigger_change_version=q.change_version)
 AND EXISTS (SELECT 1 FROM project_wait_signals s WHERE s.wait_id=q.wait_id AND s.condition_id='change'
 AND s.source_kind=q.source_kind AND s.source_id=q.source_id AND s.change_version=q.change_version
 AND s.run_id=q.run_id AND s.reason=q.reason)`, wakeupID).Scan(
		&w.rootID, &w.projectID, &w.sessionKey, &w.runID, &w.sourceKind,
		&w.sourceID, &w.changeVersion, &w.reason, &w.status, &w.claimedBy, &w.ownerRef, &w.archived)
	if errors.Is(err, sql.ErrNoRows) {
		return taskWakeDrainWakeup{}, false, nil
	}
	return w, err == nil, err
}

// drainFrozenTaskWake 只读核对冻结或归档时的原请求收据、原任务绑定与认领代次证据，
// 证据完整时结清原认领并把原唤醒行收口为已送达。证据缺失或未处理时原样保留。
func (s *Service) drainFrozenTaskWake(ctx context.Context, store *TaskStore,
	r *taskWakeRow, now time.Time) (bool, error) {
	return s.drainProjectTaskWake(ctx, store, r, now, false, false)
}

// A changed fact cannot replace an in-flight project request. Recover that
// original request first, then rearm so the next sweep observes the new fact.
func (s *Service) drainChangedProjectTaskWake(ctx context.Context, store *TaskStore,
	r *taskWakeRow, now time.Time, rearm bool) (bool, error) {
	return s.drainProjectTaskWake(ctx, store, r, now, true, rearm)
}

func (s *Service) drainProjectTaskWake(ctx context.Context, store *TaskStore,
	r *taskWakeRow, now time.Time, changed, rearm bool) (bool, error) {
	if r == nil || r.wakeID == "" || r.request == "" || r.TaskID == "" {
		return false, nil
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return false, err
	}
	request := r.request
	rootID := store.root.ID

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	wakeup, found, err := loadTaskWakeDrainWakeup(ctx, tx, r.wakeID)
	if err != nil {
		return false, err
	}
	ownerRef := "task-wake:" + r.target.UserID
	if r.project != nil {
		ownerRef = "project-task-wake:" + r.target.UserID
	}
	if !found || wakeup.status != "claimed" || wakeup.claimedBy != request ||
		wakeup.rootID != rootID || wakeup.sessionKey != r.target.SessionKey ||
		wakeup.sourceKind != string(taskWakeSource) || wakeup.sourceID != r.TaskID ||
		wakeup.changeVersion == "" || wakeup.changeVersion != r.cursor ||
		wakeup.reason == "" || wakeup.ownerRef != ownerRef ||
		r.wakeID != projectWaitWakeupID(r.waitID, taskWakeSource, r.TaskID, r.cursor) {
		return false, nil
	}

	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, r.TaskID)
	if err != nil || !ok || rec.owner != ProjectCutoverSideProject {
		return false, err
	}
	// 归档只撤销登记，冻结才推进代次。两条路径都只认发送时的代次。
	generation := rec.generation
	if rec.phase == ProjectCutoverPhaseFrozen {
		generation--
	} else if rec.phase != ProjectCutoverPhaseActive || (!wakeup.archived && !changed) {
		return false, nil
	}
	claim, found, err := loadCutoverClaimTx(ctx, tx, rootID, r.TaskID, request)
	if err != nil {
		return false, err
	}
	if wakeup.archived || rec.phase == ProjectCutoverPhaseFrozen {
		rearm = false
	}
	if !found {
		return closeUnpostedWake(ctx, store, tx, r, now, rearm, false)
	}
	if rec.owner != claim.Side ||
		claim.State != ProjectCutoverClaimClaimed && claim.State != ProjectCutoverClaimUnknown &&
			claim.State != ProjectCutoverClaimResolved {
		return false, nil
	}
	if claim.Generation != generation || claim.RunID != "" && claim.RunID != wakeup.runID ||
		claim.BindingRevision != rec.binding.Revision ||
		claim.BindingHash != projectCutoverBindingDigest(rec.binding) {
		return changed, nil
	}

	if p := r.project; p != nil && (p.Kind != "project_task_wake" ||
		p.ProjectID != rec.binding.ProjectID || wakeup.projectID != p.ProjectID ||
		p.Generation != claim.Generation || p.Revision != claim.BindingRevision) {
		return changed, nil
	}

	inbox, err := loadProjectInboxRow(ctx, tx, request)
	if errors.Is(err, ErrProjectInboxNotFound) {
		if claim.State == ProjectCutoverClaimClaimed {
			return closeUnpostedWake(ctx, store, tx, r, now, rearm, true)
		}
		return changed, nil
	}
	if err != nil {
		return false, err
	}
	receipt := inbox.receipt
	if receipt.RequestID != request || receipt.RootID != rootID ||
		receipt.ProjectID != rec.binding.ProjectID ||
		receipt.BindingVersion != rec.binding.Revision {
		return changed, nil
	}
	if receipt.State == ProjectInboxReceived || receipt.State == ProjectInboxConsumed {
		return changed, nil
	}
	if receipt.State != ProjectInboxProcessed && !(changed && receipt.State == ProjectInboxRevoked) {
		return changed, nil
	}
	if receipt.State == ProjectInboxProcessed {
		valid, err := matchesTaskWakeConfirmation(ctx, tx, inbox)
		if err != nil || !valid {
			return changed, err
		}
	}
	payload, err := parseProjectTaskEventPayload(inbox.payloadJSON)
	if err != nil || payload.RootID != rootID ||
		payload.ProjectID != rec.binding.ProjectID ||
		payload.OwnerID != rec.binding.OwnerID ||
		payload.NodeID != rec.binding.NodeID ||
		payload.RootInstance != rec.binding.RootInstance ||
		payload.Revision != rec.binding.Revision ||
		payload.ContextKey != ProjectMainContextKey ||
		payload.Target.UserID != r.target.UserID ||
		payload.Target.SessionKey != r.target.SessionKey {
		return changed, nil
	}
	var matched *projectTaskEventPayloadEvent
	for i := range payload.Events {
		if payload.Events[i].TaskID != r.TaskID {
			continue
		}
		if matched != nil {
			return changed, nil
		}
		matched = &payload.Events[i]
	}
	if matched == nil || matched.Reason != wakeup.reason || matched.RunID != wakeup.runID ||
		matched.Version != "" && matched.Version != wakeup.changeVersion {
		return changed, nil
	}
	if wakeup.archived {
		var bound bool
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(e.runflow_id,'')=?
 AND (?='' OR EXISTS(SELECT 1 FROM runflows WHERE id=? AND task_id=t.id))
 FROM tasks t LEFT JOIN task_execution_engines e ON e.task_id=t.id
 WHERE t.root_id=? AND t.id=? AND t.task_number=? AND t.archived_at<>''`,
			wakeup.runID, wakeup.runID, wakeup.runID, rootID, r.TaskID, matched.Number).Scan(&bound)
		if errors.Is(err, sql.ErrNoRows) {
			return changed, nil
		}
		if err != nil || !bound {
			return false, err
		}
	}
	event := *matched
	_ = tx.Rollback()

	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, r.TaskID)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return changed, nil
		}
		return false, err
	}
	if state.Phase != rec.phase || state.Owner != claim.Side ||
		state.Generation != rec.generation || state.Binding != rec.binding {
		return changed, nil
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return changed, nil
		}
		return false, err
	}
	if main.RootID != payload.RootID || main.ProjectID != payload.ProjectID ||
		main.ContextKey != payload.ContextKey || main.OwnerID != payload.OwnerID ||
		main.NodeID != payload.NodeID || main.RootInstance != payload.RootInstance ||
		main.Revision != payload.Revision || main.SessionKey != payload.SessionKey ||
		receipt.SessionKey != main.SessionKey || r.project != nil && r.target.SessionKey != main.SessionKey {
		return changed, nil
	}

	if wakeup.archived && receipt.State == ProjectInboxRevoked {
		return changed, nil
	}
	result := TaskWakeDelivered
	if receipt.State == ProjectInboxRevoked {
		result = TaskWakeClosed
	}
	if claim.State == ProjectCutoverClaimResolved {
		expected, err := taskWakeClaimEvidenceJSON(claim.Side, request, result, &receipt)
		if err != nil || claim.EvidenceJSON != expected {
			return false, err
		}
	} else if err := settleTaskWakeClaims(ctx, store, []taskWakeClaimRef{{
		taskID: r.TaskID, effectID: request, side: claim.Side,
		state: claim.State, evidence: claim.EvidenceJSON,
	}}, result, &receipt); err != nil {
		return false, err
	}

	settled := *r
	settled.TaskWakeEvent = TaskWakeEvent{
		TaskID: r.TaskID, RunID: event.RunID, Reason: event.Reason,
		Number: event.Number, RootID: rootID, Phase: event.Phase,
		Attempt: event.Attempt, At: event.At, Version: event.Version,
	}
	if wakeup.archived {
		// 错误或停滞可能早于完成。只结束原唤醒，不走非终态事件的重新订阅。
		return finishArchivedTaskWake(ctx, store, settled, now)
	}
	if err := store.settleTaskWakes(ctx, []taskWakeRow{settled}, request, now,
		result, rearm, ""); err != nil {
		return false, err
	}
	return true, nil
}

func matchesTaskWakeConfirmation(ctx context.Context, tx *sql.Tx, inbox projectInboxRow) (bool, error) {
	r := inbox.receipt
	msg, err := findExistingProjectDialogMessage(ctx, tx, r.RootID, r.ProjectID, ProjectMainContextKey,
		projectTaskEventClientMessageID(r.RequestID), "")
	if err != nil || msg == nil {
		return false, err
	}
	if msg.ID == "" || msg.ReplyID != projectDialogInboxRequestID(msg.ID) || r.TurnID != msg.ReplyID ||
		(r.ProcessEvidence != projectTaskEventEvidence(msg.ID) && r.ProcessEvidence != projectTaskEventSkippedEvidence(msg.ID)) || projectTaskEventReceiptMatches(inbox, *msg) != nil {
		return false, nil
	}
	hash, err := projectInboxRequestHash(ProjectInboxRequest{
		Scope: ProjectInboxScope{RootID: r.RootID, ProjectID: r.ProjectID, SessionKey: r.SessionKey},
		Body:  inbox.body, PayloadJSON: inbox.payloadJSON, BindingVersion: r.BindingVersion,
	})
	return hash == r.PayloadHash, err
}

func finishArchivedTaskWake(ctx context.Context, store *TaskStore, row taskWakeRow, now time.Time) (bool, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	stamp := formatProjectWaitTime(now)
	if err := updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups
 SET status='done',completed_at=?,updated_at=?,last_error=''
 WHERE wakeup_id=? AND status='claimed' AND claimed_by=?`, stamp, stamp, row.wakeID, row.request); err != nil {
		return false, err
	}
	if err := store.taskWakeStallDeliver(ctx, tx, row.TaskWakeEvent, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// 冻结中的旧认领和归档时已路由到项目的认领均需等原回执。
// 后者可能来自接管前的普通订阅，不能按会话终态提前取消。
func taskWakeFrozenClaimHold(ctx context.Context, store *TaskStore, r *taskWakeRow) (bool, error) {
	if r == nil || r.wakeID == "" || r.request == "" || r.TaskID == "" {
		return false, nil
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return false, err
	}
	var hold bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM project_wait_wakeups w
 JOIN project_task_routes c ON c.root_id=w.root_id AND c.task_id=w.source_id
 JOIN project_task_cutover_claims a ON a.root_id=c.root_id AND a.task_id=c.task_id AND a.effect_id=w.claimed_by
 WHERE w.wakeup_id=? AND w.status='claimed' AND w.claimed_by=? AND c.root_id=? AND c.task_id=?
 AND ((c.phase=? AND a.state<>?) OR (a.side=? AND EXISTS (
 SELECT 1 FROM tasks t WHERE t.root_id=c.root_id AND t.id=c.task_id AND t.archived_at<>''))))`,
		r.wakeID, r.request, store.root.ID, r.TaskID, ProjectCutoverPhaseFrozen,
		ProjectCutoverClaimResolved, ProjectCutoverSideProject).Scan(&hold)
	return hold, err
}
