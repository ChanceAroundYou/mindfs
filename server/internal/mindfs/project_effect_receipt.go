package mindfs

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// The effect and its receipt must commit together. Never infer authorship from
// current task state (an unrelated manual action can produce the same state).
type projectEffectKey struct{}
type projectEffect struct {
	action, task, run, kind, digest, routineStamp, ownerOutcome, operator, decidedBy string
	delivery                                                                         *ProjectContext
}

func (r *projectActionResume) effect(p projectCloseoutProposal) projectEffect {
	e := projectEffect{action: p.actionID(), task: p.Args.TaskID, run: p.Args.RunID, kind: p.Kind, digest: projectPayloadHash(r.snap.Payload)}
	if p.Kind == "archive_task" && p.BackgroundArchive {
		e.delivery = &ProjectContext{ProjectID: p.Ref.ProjectID, RootID: p.Ref.RootID, NodeID: p.Ref.NodeID, Ref: p.Ref, Revision: p.Ref.Revision, RootInstance: p.Ref.RootInstance, OwnerID: p.Owner, ContextKey: ProjectMainContextKey, SessionKey: RouterSessionKeyForProjectContext(p.Ref.ProjectID, ProjectMainContextKey)}
	}
	if p.Kind == "record_acceptance" && strings.Contains(p.Stamp, ":tier-routine:") {
		e.routineStamp = p.Stamp
	}
	if p.Kind == "disposition" {
		e.operator, e.decidedBy = r.ask.UserID, string(r.ask.DecidedBy)
	}
	if d := p.Args.OwnerDecision; d != nil {
		e.ownerOutcome, e.operator, e.decidedBy = d.Outcome, r.ask.UserID, string(r.ask.DecidedBy)
	}
	return e
}

func (e projectEffect) event() TaskEvent {
	payload := map[string]any{"action_id": e.action, "run_id": e.run, "kind": e.kind, "digest": e.digest}
	if e.ownerOutcome != "" {
		payload["owner_outcome"], payload["operator"], payload["decided_by"] = e.ownerOutcome, e.operator, e.decidedBy
	}
	if e.routineStamp != "" {
		payload["routine_stamp"] = e.routineStamp
	}
	return TaskEvent{ID: "project-effect:" + e.action, TaskID: e.task, Type: "project_effect", Payload: eventPayload(payload), CreatedAt: time.Now().UTC()}
}

func recordProjectEffect(ctx context.Context, tx *sql.Tx, task, run, kind string) error {
	e, ok := ctx.Value(projectEffectKey{}).(projectEffect)
	if !ok {
		return nil
	}
	if e.kind != kind || e.task != task || e.run != run {
		return ErrProjectActionSubmitConflict
	}
	if err := checkReviewFence(ctx, tx, task); err != nil {
		return err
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
