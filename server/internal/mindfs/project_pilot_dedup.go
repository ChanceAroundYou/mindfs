package mindfs

import (
	"context"
	"fmt"
	"strings"
)

const projectPilotSkippedEvidencePrefix = "pilot:existing-start:"

// preparePilotTaskProposal retires only the exact, current-binding pilot message
// when its task already has a bound run or an open start approval.
func (rs *RouterService) preparePilotTaskProposal(ctx context.Context, binding ProjectContext, in *ProjectContextRunInput) (bool, error) {
	if in.dialog == nil || in.dialog.Origin != ProjectDialogOriginUser || in.dialog.Source != "pilot" ||
		!strings.HasPrefix(in.dialog.ClientMessageID, "pilot-") || !strings.HasPrefix(in.dialog.Timeline, "task-") {
		return false, nil
	}
	taskID := strings.TrimPrefix(in.dialog.Timeline, "task-")
	if !projectHintID(taskID) || binding.ContextKey != ProjectMainContextKey ||
		in.dialog.RootID != binding.RootID || in.dialog.ProjectID != binding.ProjectID ||
		in.dialog.ContextKey != binding.ContextKey || in.dialog.OwnerID != binding.OwnerID {
		return false, nil
	}
	store := rs.taskStore()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return false, err
	}
	if !found || current != binding {
		return false, ErrProjectInboxTargetMismatch
	}
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+` WHERE id=?`, in.dialog.ID))
	if err != nil {
		return false, err
	}
	if !projectDialogCallerMatchesStored(msg, *in.dialog) || msg.RootID != binding.RootID || msg.ProjectID != binding.ProjectID ||
		msg.ContextKey != binding.ContextKey || msg.OwnerID != binding.OwnerID ||
		msg.Origin != ProjectDialogOriginUser || msg.Source != "pilot" ||
		msg.Timeline != "task-"+taskID || !strings.HasPrefix(msg.ClientMessageID, "pilot-") {
		return false, ErrProjectInboxTargetMismatch
	}
	requestID := "dialog:" + msg.ID
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if err != nil {
		return false, err
	}
	if row.receipt.RootID != binding.RootID || row.receipt.ProjectID != binding.ProjectID ||
		row.receipt.SessionKey != binding.SessionKey || row.receipt.TaskID != "" || row.receipt.BindingVersion != binding.Revision ||
		row.body != msg.Body {
		return false, ErrProjectInboxTargetMismatch
	}
	if row.receipt.State == ProjectInboxProcessed && row.receipt.ProcessEvidence == projectPilotSkippedEvidencePrefix+msg.ID {
		return true, nil
	}
	if row.receipt.State != ProjectInboxReceived {
		return false, fmt.Errorf("%w: %s state=%s", ErrProjectDialogAlreadyConsumed, requestID, row.receipt.State)
	}
	target, ok, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, ProjectTaskContextKey(taskID))
	if err != nil || !ok || target.Ref != binding.Ref || target.OwnerID != binding.OwnerID || target.TaskID != taskID {
		return false, err
	}
	// A short workflow can finish before the dispatcher sees the fallback.
	// Its current Run still proves the original launch took place.
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
    SELECT 1 FROM task_execution_engines e JOIN runflows r ON r.id=e.runflow_id AND r.task_id=e.task_id
    WHERE e.task_id=? AND e.engine=?
    UNION ALL SELECT 1 FROM pending_asks WHERE root_id=? AND task_id=? AND kind=? AND action_kind=?
    AND status IN ('pending','answering','approved','executing','execution_unknown'))`,
		taskID, EngineWorkflow, binding.RootID, taskID, PendingAskKindApproval, PendingAskActionProjectStartWorkflow).Scan(&active)
	if err != nil {
		return false, err
	}
	if !active {
		return false, nil
	}
	inbox := store.ProjectInbox().WithTx(tx)
	_, changed, err := inbox.Consume(ctx, ProjectInboxConsume{RequestID: requestID, TurnID: "dialog:" + msg.ID,
		Target: ProjectInboxTarget{RootID: binding.RootID, ProjectID: binding.ProjectID, SessionKey: binding.SessionKey, BindingVersion: binding.Revision}})
	if err != nil {
		return false, err
	}
	if !changed {
		return false, ErrProjectDialogAlreadyConsumed
	}
	if _, _, err := inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: requestID, Evidence: projectPilotSkippedEvidencePrefix + msg.ID}); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE router_pending_user_inputs SET state='cancelled', updated_at=?
 WHERE root_id=? AND scope_key=? AND message_id=? AND state='pending'`, formatRouterReplyTime(inbox.clockNow()), binding.RootID, projectDialogScopeKey(binding.ProjectID, binding.ContextKey), msg.ID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
