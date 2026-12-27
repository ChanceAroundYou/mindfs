package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type projectInstructionReceipt struct {
	RequestID         string `json:"request_id"`
	State             string `json:"state"`
	WorkflowChoice    string `json:"workflow_choice,omitempty"`
	WorkflowVersionID string `json:"workflow_version_id,omitempty"`
}

// A task comment can be retried after the original queue entry was consumed.
// Do not depend on a current pilot or on the project still owning this task.
func settledProjectComment(ctx context.Context, tx *sql.Tx, root string, in PostCommentInput) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='project_task_cutover_claims')").Scan(&exists); err != nil || !exists {
		return false, err
	}
	effect := "task-instruction:" + in.CommentID
	claim, found, err := loadCutoverClaimTx(ctx, tx, root, in.TaskID, effect)
	if err != nil || !found || claim.Side != ProjectCutoverSideProject || claim.State != ProjectCutoverClaimResolved {
		return false, err
	}
	var proof projectInstructionReceipt
	if json.Unmarshal([]byte(claim.EvidenceJSON), &proof) != nil || proof.State != string(ProjectInboxProcessed) || proof.RequestID == "" {
		return false, ErrProjectCutoverEvidenceMissing
	}
	// Older receipts contain no selection. Only the default can be replayed.
	if proof.WorkflowChoice == "" {
		proof.WorkflowChoice = CommentWorkflowChoiceEmpty
	}
	if proof.WorkflowChoice != in.WorkflowChoice || proof.WorkflowVersionID != in.WorkflowVersionID {
		return false, ErrCommentConflict
	}
	var original string
	err = tx.QueryRowContext(ctx, `SELECT m.body FROM project_dialog_messages m
 JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id
 WHERE i.request_id=? AND i.state='processed' AND i.body=m.body AND i.task_id=''
 AND m.root_id=? AND m.source=? AND m.client_message_id=? AND m.timeline='task-instruction' AND m.origin=?`,
		proof.RequestID, root, "task:"+in.TaskID, effect, ProjectDialogOriginUser).Scan(&original)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrProjectCutoverEvidenceMissing
	}
	if err != nil {
		return false, err
	}
	if original != in.Body {
		return false, ErrCommentConflict
	}
	// A crash between claim settlement and queue cleanup may leave the
	// original row pending. Let normal delivery finish that cleanup.
	var pending bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM message_queue WHERE task_id=? AND id=?)", in.TaskID, in.CommentID).Scan(&pending)
	return !pending, err
}
