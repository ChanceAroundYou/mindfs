package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Only the archive transaction creates this row. It has no inbox request,
// pending user input or dispatch target. Its sequence belongs to the chat.
const projectDeliveryOrigin = "task_delivery"

// An archived result is visible only to its original main dialog while
// the user's source request remains visible under the same binding.
const visibleDelivery = `origin=? AND source=? AND owner_id=? AND state='processed'
 AND EXISTS (SELECT 1 FROM project_inbox_messages i WHERE i.request_id='dialog:'||project_dialog_messages.reply_to_id
 AND i.root_id=project_dialog_messages.root_id AND i.project_id=project_dialog_messages.project_id
 AND i.task_id='' AND i.session_key=? AND i.binding_version=? AND i.state IN ('consumed','processed'))`

func deliverySource(b ProjectContext) string {
	return "delivery:" + projectPayloadHash(b.RootInstance+"\x00"+b.NodeID+"\x00"+b.SessionKey+"\x00"+fmt.Sprint(b.Revision))
}

// Archive and feedback commit together. A manual archive, exception, user
// turn or legacy task without a verified workspace origin stays silent.
func recordProjectDelivery(ctx context.Context, tx *sql.Tx, task Task, e projectEffect) error {
	if e.delivery == nil || task.Status != StatusSuccess || task.RootID != e.delivery.RootID || e.kind != "archive_task" || e.task != task.ID {
		return nil
	}
	main := *e.delivery
	current, found, err := lookupProjectContext(ctx, tx, main.RootID, main.ProjectID, main.ContextKey)
	if err != nil {
		return err
	}
	if !found || current != main {
		return ErrProjectInboxTargetMismatch
	}
	original, err := splitOriginFrom(ctx, tx, main, task.ID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errOriginalRequestUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	// The task passed by SetTaskArchived was read before the transaction.
	// Check the status and summary again under the archive write lock.
	var payload, decision, currentSummary string
	err = tx.QueryRowContext(ctx, `SELECT d.payload_json,c.decision_id,t.result_summary FROM task_completion c
 JOIN tasks t ON t.id=c.task_id AND t.status=? AND t.archived_at=?
 JOIN project_decisions d ON d.project_id=? AND d.decision_id=c.decision_id AND d.kind='project_complete_task'
 WHERE c.task_id=? AND c.run_id=? AND c.status=?`, StatusSuccess, task.ArchivedAt, main.ProjectID, task.ID, e.run, CompletionStatusCompleted).Scan(&payload, &decision, &currentSummary)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var p projectCloseoutProposal
	if json.Unmarshal([]byte(payload), &p) != nil || p.Ref != main.Ref || p.Owner != main.OwnerID || p.Kind != "complete_task" ||
		p.Decision != decision || p.Args.TaskID != task.ID || p.Args.RunID != e.run || p.Args.ActionSeq == nil {
		return nil
	}
	summary := strings.TrimSpace(p.Args.Summary)
	if summary == "" || summary != strings.TrimSpace(currentSummary) {
		return nil
	}
	summary, _ = redactRouterReadContent(summary)
	id := "delivery:" + p.actionID()
	_, err = tx.ExecContext(ctx, `INSERT INTO project_dialog_messages
 (id,root_id,project_id,context_key,owner_id,seq,reply_id,reply_to_id,body,origin,source,timeline,state,created_at)
 SELECT ?,?,?,?,?,COALESCE(MAX(seq),0)+1,?,?,?,?,?,'project-main','processed',?
 FROM project_dialog_messages WHERE root_id=? AND project_id=? AND context_key=?
 ON CONFLICT(id) DO NOTHING`, id, main.RootID, main.ProjectID, main.ContextKey, main.OwnerID,
		id, original.ID, fmt.Sprintf("#%d 已完成并归档。%s", task.TaskNumber, summary), projectDeliveryOrigin, deliverySource(main), task.ArchivedAt,
		main.RootID, main.ProjectID, main.ContextKey)
	return err
}
