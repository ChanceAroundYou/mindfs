package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Project Router 8b 冻结收尾（G-WTQ）：冻结后只按原请求、原任务与代次证据
// 读出原认领并结清，不重调模型、不重投。收到或消费都不算处理，缺证保持阻塞。

type taskWakeDrainWakeup struct {
	rootID, projectID, sessionKey, runID string
	sourceKind, sourceID, changeVersion  string
	reason, status, claimedBy, ownerRef  string
}

func loadTaskWakeDrainWakeup(ctx context.Context, q messageQueueExecer,
	wakeupID string) (taskWakeDrainWakeup, bool, error) {
	var w taskWakeDrainWakeup
	err := q.QueryRowContext(ctx, `
SELECT root_id, project_id, session_key, run_id, source_kind, source_id,
       change_version, reason, status, COALESCE(claimed_by,''), owner_ref
FROM project_wait_wakeups WHERE wakeup_id = ?`, wakeupID).Scan(
		&w.rootID, &w.projectID, &w.sessionKey, &w.runID, &w.sourceKind,
		&w.sourceID, &w.changeVersion, &w.reason, &w.status, &w.claimedBy, &w.ownerRef)
	if errors.Is(err, sql.ErrNoRows) {
		return taskWakeDrainWakeup{}, false, nil
	}
	if err != nil {
		return taskWakeDrainWakeup{}, false, err
	}
	return w, true, nil
}

// drainFrozenTaskWake 只读核对冻结中的原请求收据、原任务绑定与认领代次证据，
// 证据完整时结清原认领并把原唤醒行收口为已送达。证据缺失或未处理时原样保留。
func (s *Service) drainFrozenTaskWake(ctx context.Context, store *TaskStore,
	r *taskWakeRow, now time.Time) (bool, error) {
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
	rollback := func() { _ = tx.Rollback() }

	wakeup, found, err := loadTaskWakeDrainWakeup(ctx, tx, r.wakeID)
	if err != nil {
		rollback()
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
		wakeup.reason == "" || wakeup.ownerRef != ownerRef {
		rollback()
		return false, nil
	}

	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, r.TaskID)
	if err != nil {
		rollback()
		return false, err
	}
	if !ok || rec.phase != ProjectCutoverPhaseFrozen {
		rollback()
		return false, nil
	}
	claim, found, err := loadCutoverClaimTx(ctx, tx, rootID, r.TaskID, request)
	if err != nil {
		rollback()
		return false, err
	}
	if !found || claim.Side != ProjectCutoverSideProject || rec.owner != claim.Side ||
		claim.State != ProjectCutoverClaimClaimed && claim.State != ProjectCutoverClaimUnknown &&
			claim.State != ProjectCutoverClaimResolved {
		rollback()
		return false, nil
	}
	if claim.Generation != rec.generation-1 ||
		claim.BindingRevision != rec.binding.Revision ||
		claim.BindingHash != projectCutoverBindingDigest(rec.binding) {
		rollback()
		return false, nil
	}

	// A native subscription is scoped to the generation before the freeze.
	if p := r.project; p != nil && (p.Kind != "project_task_wake" ||
		p.ProjectID != rec.binding.ProjectID || wakeup.projectID != p.ProjectID ||
		p.Generation != claim.Generation || p.Revision != claim.BindingRevision) {
		rollback()
		return false, nil
	}

	inbox, err := loadProjectInboxRow(ctx, tx, request)
	if errors.Is(err, ErrProjectInboxNotFound) {
		rollback()
		return false, nil
	}
	if err != nil {
		rollback()
		return false, err
	}
	receipt := inbox.receipt
	if receipt.RequestID != request || receipt.RootID != rootID ||
		receipt.ProjectID != rec.binding.ProjectID ||
		receipt.BindingVersion != rec.binding.Revision ||
		receipt.SessionKey == "" ||
		receipt.State != ProjectInboxProcessed || receipt.TurnID == "" ||
		receipt.PayloadHash == "" ||
		strings.TrimSpace(receipt.ProcessEvidence) == "" || inbox.payloadJSON == "" {
		rollback()
		return false, nil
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
		rollback()
		return false, nil
	}
	var matched *projectTaskEventPayloadEvent
	for i := range payload.Events {
		if payload.Events[i].TaskID != r.TaskID {
			continue
		}
		if matched != nil {
			rollback()
			return false, nil
		}
		matched = &payload.Events[i]
	}
	if matched == nil || matched.Reason != wakeup.reason || matched.RunID != wakeup.runID ||
		matched.Version != "" && matched.Version != wakeup.changeVersion {
		rollback()
		return false, nil
	}
	event := *matched
	rollback()

	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, r.TaskID)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return false, nil
		}
		return false, err
	}
	if state.Phase != ProjectCutoverPhaseFrozen || state.Owner != claim.Side ||
		state.Generation != rec.generation || state.Binding != rec.binding {
		return false, nil
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return false, nil
		}
		return false, err
	}
	if main.RootID != payload.RootID || main.ProjectID != payload.ProjectID ||
		main.ContextKey != payload.ContextKey || main.OwnerID != payload.OwnerID ||
		main.NodeID != payload.NodeID || main.RootInstance != payload.RootInstance ||
		main.Revision != payload.Revision || main.SessionKey != payload.SessionKey ||
		receipt.SessionKey != main.SessionKey || r.project != nil && r.target.SessionKey != main.SessionKey {
		return false, nil
	}

	if claim.State == ProjectCutoverClaimResolved {
		result, ok := parseTaskWakeClaimResult(claim, request)
		if !ok || result != TaskWakeDelivered {
			return false, nil
		}
	} else if err := settleTaskWakeClaims(ctx, store, []taskWakeClaimRef{{
		taskID: r.TaskID, effectID: request, side: claim.Side,
		state: claim.State, evidence: claim.EvidenceJSON,
	}}, TaskWakeDelivered, &receipt); err != nil {
		return false, err
	}

	settled := *r
	settled.TaskWakeEvent = TaskWakeEvent{
		TaskID: r.TaskID, RunID: event.RunID, Reason: event.Reason,
		Number: event.Number, RootID: rootID, Phase: event.Phase,
		Attempt: event.Attempt, At: event.At, Version: event.Version,
	}
	settled.cursor = wakeup.changeVersion
	if err := store.settleTaskWakes(ctx, []taskWakeRow{settled}, request, now,
		TaskWakeDelivered, false, ""); err != nil {
		return false, err
	}
	return true, nil
}

// taskWakeFrozenClaimHold 阻止冻结中的旧行在任务更新、归档或缺失时被提前清理：
// 原认领未结清前保留原唤醒行，等待原请求取得处理证据后由收尾入口结清。
func taskWakeFrozenClaimHold(ctx context.Context, store *TaskStore, r *taskWakeRow) (bool, error) {
	if r == nil || r.wakeID == "" || r.request == "" || r.TaskID == "" {
		return false, nil
	}
	var status, claimedBy string
	err := store.db.QueryRowContext(ctx, `
SELECT status, COALESCE(claimed_by,'') FROM project_wait_wakeups WHERE wakeup_id = ?`,
		r.wakeID).Scan(&status, &claimedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != "claimed" || claimedBy != r.request {
		return false, nil
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return false, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	rec, ok, err := loadCutoverRecordTx(ctx, tx, store.root.ID, r.TaskID)
	if err != nil || !ok || rec.phase != ProjectCutoverPhaseFrozen {
		return false, err
	}
	claim, found, err := loadCutoverClaimTx(ctx, tx, store.root.ID, r.TaskID, r.request)
	if err != nil || !found {
		return false, err
	}
	return claim.State != ProjectCutoverClaimResolved, nil
}
