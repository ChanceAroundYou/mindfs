package kanban

import (
	"context"
	"database/sql"
	"errors"
)

func splitOrigin(ctx context.Context, store *TaskStore, main ProjectContext, task string) (ProjectDialogMessage, error) {
	return splitOriginFrom(ctx, store.db, main, task)
}

var errOriginalRequestUnavailable = errors.New("original project request unavailable")

func splitOriginFrom(ctx context.Context, q messageQueueExecer, main ProjectContext, task string) (ProjectDialogMessage, error) {
	var original, body string
	err := q.QueryRowContext(ctx, `SELECT json_extract(e.payload_json,'$.project_split.message_id'),json_extract(e.payload_json,'$.input')
 FROM task_events e JOIN project_task_routes r ON r.task_id=e.task_id
 WHERE e.type='task_created' AND e.task_id=? AND r.root_id=? AND r.project_id=? AND r.phase='active'
 AND r.binding_revision=? AND r.root_instance=? AND json_valid(e.payload_json)
 AND json_extract(e.payload_json,'$.project_intake')=1 AND json_extract(e.payload_json,'$.project_split.message_id') IS NOT NULL LIMIT 1`, task, main.RootID, main.ProjectID, main.Revision, main.RootInstance).Scan(&original, &body)
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	m, err := scanProjectDialogMessage(q.QueryRowContext(ctx, projectDialogSelect+` WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=?`, original, main.RootID, main.ProjectID, main.ContextKey, main.OwnerID))
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	if !workspaceTaskRequest(m) || m.Body != body {
		return ProjectDialogMessage{}, sql.ErrNoRows
	}
	r, err := loadProjectInboxRow(ctx, q, projectDialogInboxRequestID(m.ID))
	if err != nil && !errors.Is(err, ErrProjectInboxNotFound) {
		return ProjectDialogMessage{}, err
	}
	if err != nil || r.receipt.SessionKey != main.SessionKey || r.receipt.BindingVersion != main.Revision ||
		(r.receipt.State != ProjectInboxConsumed && r.receipt.State != ProjectInboxProcessed) || r.body != body {
		return ProjectDialogMessage{}, errOriginalRequestUnavailable
	}
	return m, nil
}
