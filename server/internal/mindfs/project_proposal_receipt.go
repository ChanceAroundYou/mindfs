package mindfs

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

// TaskDispatchStatus reports independent observations. In particular, a pending
// task without a project binding is not a queued project proposal.
func (s *Service) TaskDispatchStatus(ctx context.Context, task Task) map[string]any {
	out := map[string]any{"binding": "unavailable", "run_state": "unavailable"}
	store, err := s.taskStore(task.RootID)
	if err != nil {
		return out
	}

	// Reading dispatch state must not load every node output.
	bound, err := store.BoundRunflowID(ctx, task.ID)
	if err == nil {
		var id string
		err = store.db.QueryRowContext(ctx, `SELECT id FROM runflows WHERE task_id=? AND (?='' OR id=?) ORDER BY created_at DESC,rowid DESC LIMIT 1`, task.ID, bound, bound).Scan(&id)
		if err == nil {
			out["run_state"] = "recorded"
			out["run_id"] = id
		} else if errors.Is(err, sql.ErrNoRows) && bound == "" {
			out["run_state"] = "no_current_run"
		}
	}
	if out["run_state"] == "no_current_run" && task.Status == StatusPending {
		var id, kind, state, at string
		err = store.db.QueryRowContext(ctx, `SELECT id,kind,status,updated_at FROM router_events WHERE root_id=? AND task_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1`, task.RootID, task.ID).Scan(&id, &kind, &state, &at)
		switch {
		case err == nil:
			out["last_router_event"] = map[string]string{"id": id, "kind": kind, "status": state, "updated_at": at}
		case errors.Is(err, sql.ErrNoRows):
			out["last_router_event"] = "no_record"
		default:
			out["last_router_event"] = "unavailable"
		}
	}
	route, err := store.ProjectCutover().ResolveTask(ctx, task.RootID, task.ID)
	if err != nil {
		return out
	}
	if route.Binding.ProjectID == "" {
		out["binding"] = "unbound"
		return out
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, route.Binding)
	if err != nil {
		return out
	}
	out["binding"] = "bound"
	out["phase"] = route.Phase
	attachProjectProposalReceipt(ctx, store, main, task, out)
	return out
}
