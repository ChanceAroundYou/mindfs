package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// An event can resume an existing decomposition. Its text, including any
// Worker output, is never used as a user instruction. Reuse the original
// message ID and sequence namespace across every wake and process restart.
func (rs *RouterService) eventIntakeOrigin(ctx context.Context, main ProjectContext, msg ProjectDialogMessage, active bool) (ProjectDialogMessage, bool) {
	var none ProjectDialogMessage
	id, ok := projectTaskEventRequestID(msg)
	if !ok || strings.HasPrefix(id, projectDeferredRequestPrefix) || !authoritativeMainContext(main, msg.RootID) {
		return none, false
	}
	store := rs.taskStore()
	row, err := loadProjectInboxRow(ctx, store.db, id)
	if err != nil || projectTaskEventBindingMatches(row, msg, main) != nil {
		return none, false
	}
	if active {
		if row.receipt.State != ProjectInboxConsumed || row.receipt.TurnID != "dialog:"+msg.ID {
			return none, false
		}
	} else if row.receipt.State != ProjectInboxReceived {
		return none, false
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return none, false
	}
	var source ProjectDialogMessage
	for _, ev := range payload.Events {
		p := rs.service.taskPilot(main.RootID, ev.TaskID)
		if p == nil || p.injected || p.ownerRevision <= 0 || !p.ExpiresAt.IsZero() || !rs.service.taskPilotStatus(ctx, main, ev.TaskID).Eligible {
			return none, false
		}
		original, err := splitOrigin(ctx, store, main, ev.TaskID)
		if err != nil || source.ID != "" && original.ID != source.ID {
			return none, false
		}
		source = original
	}
	return source, source.ID != ""
}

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
