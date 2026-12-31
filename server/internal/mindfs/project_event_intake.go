package mindfs

import (
	"context"
	"database/sql"
	"errors"
)

func splitOrigin(ctx context.Context, store *TaskStore, main ProjectContext, task string) (ProjectDialogMessage, error) {
	var original, body string
	err := store.db.QueryRowContext(ctx, `SELECT json_extract(e.payload_json,'$.project_split.message_id'),json_extract(e.payload_json,'$.input')
 FROM task_events e JOIN project_task_routes r ON r.task_id=e.task_id
 WHERE e.type='task_created' AND e.task_id=? AND r.root_id=? AND r.project_id=? AND r.phase='active'
 AND r.binding_revision=? AND r.root_instance=? AND json_valid(e.payload_json)
 AND json_extract(e.payload_json,'$.project_intake')=1 LIMIT 1`, task, main.RootID, main.ProjectID, main.Revision, main.RootInstance).Scan(&original, &body)
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	m, err := scanProjectDialogMessage(store.db.QueryRowContext(ctx, projectDialogSelect+` WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=?`, original, main.RootID, main.ProjectID, main.ContextKey, main.OwnerID))
	if err != nil || !workspaceTaskRequest(m) || m.Body != body {
		return ProjectDialogMessage{}, sql.ErrNoRows
	}
	r, err := loadProjectInboxRow(ctx, store.db, projectDialogInboxRequestID(m.ID))
	if err != nil || r.receipt.SessionKey != main.SessionKey || r.receipt.BindingVersion != main.Revision ||
		(r.receipt.State != ProjectInboxConsumed && r.receipt.State != ProjectInboxProcessed) || r.body != body {
		return ProjectDialogMessage{}, errors.New("original project request unavailable")
	}
	return m, nil
}
