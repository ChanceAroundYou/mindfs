package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The effect and its receipt must commit together. Never infer authorship from
// current task state (an unrelated manual action can produce the same state).
type projectEffectKey struct{}
type projectEffect struct{ action, task, run, kind, digest string }

func (r *projectActionResume) effect(p projectCloseoutProposal) projectEffect {
	return projectEffect{p.actionID(), p.Args.TaskID, p.Args.RunID, p.Kind, projectPayloadHash(r.snap.Payload)}
}

func (e projectEffect) event() TaskEvent {
	return TaskEvent{ID: "project-effect:" + e.action, TaskID: e.task, Type: "project_effect", Payload: eventPayload(map[string]any{"action_id": e.action, "run_id": e.run, "kind": e.kind, "digest": e.digest}), CreatedAt: time.Now().UTC()}
}

func recordProjectEffect(ctx context.Context, tx *sql.Tx, task, run, kind string) error {
	e, ok := ctx.Value(projectEffectKey{}).(projectEffect)
	if !ok {
		return nil
	}
	if e.kind != kind || e.task != task || e.run != run {
		return ErrProjectActionSubmitConflict
	}
	return insertTaskEvent(ctx, tx, e.event())
}

func (r *projectActionResume) verifyProjectEffect(ctx context.Context, p projectCloseoutProposal) error {
	want := r.effect(p).event()
	var data string
	err := r.store.db.QueryRowContext(ctx, "SELECT payload_json FROM task_events WHERE id=? AND task_id=? AND type=?", want.ID, want.TaskID, want.Type).Scan(&data)
	if err != nil || data != want.Payload {
		return fmt.Errorf("%w: no matching %s receipt", ErrProjectActionSubmitUnknown, p.Kind)
	}
	return nil
}
