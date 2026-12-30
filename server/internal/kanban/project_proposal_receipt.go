package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// A pilot message is a request to propose a workflow. Its inbox receipt says
// nothing about approval or execution. Only inspect the latest such message
// in this main binding, never a desktop message sharing the task timeline.
func attachProjectProposalReceipt(ctx context.Context, store *TaskStore, main ProjectContext, task Task, progress map[string]any) {
	if task.RootID != main.RootID || task.Status != StatusPending || task.ArchivedAt != "" || progress["run_state"] != "no_current_run" {
		return
	}
	var state string
	err := store.db.QueryRowContext(ctx, `SELECT i.state FROM project_dialog_messages m
 JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id
 WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=?
 AND m.source='pilot' AND m.timeline=? AND m.client_message_id GLOB 'pilot-*'
 AND i.session_key=? AND i.binding_version=? AND i.task_id=''
 ORDER BY m.seq DESC LIMIT 1`, main.RootID, main.ProjectID, main.ContextKey, main.OwnerID, ProjectDialogOriginUser,
		"task-"+task.ID, main.SessionKey, main.Revision).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		state = "no_record"
	case err != nil:
		state = "unavailable"
	}
	progress["proposal_receipt"] = state
}
