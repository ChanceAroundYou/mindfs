package kanban

import (
	"context"
	"time"
)

type projectTransitionKey struct{}
type projectTransition struct {
	effect projectEffect
	event  string
}

func withoutProjectTransition(ctx context.Context) context.Context {
	if _, ok := ctx.Value(projectTransitionKey{}).(projectTransition); !ok {
		return ctx
	}
	return context.WithValue(ctx, projectTransitionKey{}, struct{}{})
}

// A transition receipt is written only alongside the final operator event.
// The run is rechecked in the same transaction so a replaced binding cannot
// give the original action credit for another run's transition.
func recordProjectTransition(ctx context.Context, store *TaskStore, task, status string, event TaskEvent, tr projectTransition) error {
	if tr.effect.kind != "control_run" || tr.effect.task != task || tr.effect.run == "" || tr.effect.action == "" || tr.effect.digest == "" || event.Type != tr.event || (tr.event == "task_paused" && status != StatusPending) || (tr.event == "resumed" && status != StatusRunning) || (tr.event != "task_paused" && tr.event != "resumed") {
		return ErrProjectActionSubmitConflict
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkCurrentWorkflowTx(ctx, tx, task, tr.effect.run); err != nil {
		return err
	}
	var current string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=? AND root_id=? AND archived_at=''", task, store.root.ID).Scan(&current); err != nil {
		return err
	}
	if current != StatusPending && current != StatusRunning {
		return ErrProjectActionSubmitUnknown
	}
	now := store.now().UTC()
	if status == StatusRunning && current != StatusRunning {
		gate := &projectRepairGateState{}
		if err := gateProjectExecInTx(ctx, tx, task, now, gate); err != nil {
			return err
		}
		if gate.hit {
			if err := tx.Commit(); err != nil {
				return err
			}
			return ErrProjectExecLimitReached
		}
	}
	if err := store.applyTaskStatusTx(ctx, tx, task, status, false, now.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err = insertTaskEvent(ctx, tx, event); err != nil {
		return err
	}
	if err = recordProjectEffect(context.WithValue(ctx, projectEffectKey{}, tr.effect), tx, task, tr.effect.run, "control_run"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if current == StatusRunning && status == StatusPending && store.onExecRelease != nil {
		store.onExecRelease(ctx, store.root.ID, task)
	}
	return nil
}

type projectTransitionRunKey struct{}

// Match the Run actually selected for the operation before any effects.
func validateProjectTransitionBinding(transitionCtx context.Context, task Task, run *Runflow) error {
	tr, ok := transitionCtx.Value(projectTransitionKey{}).(projectTransition)
	if !ok {
		return nil
	}
	if tr.effect.kind != "control_run" || tr.effect.task != task.ID || tr.effect.run == "" || run == nil || run.ID != tr.effect.run || run.TaskID != task.ID {
		return ErrProjectActionSubmitUnknown
	}
	return nil
}

// A background driver must not reuse the approval of the call that woke it.
func workflowWakeContext(ctx context.Context) context.Context {
	for _, key := range []any{projectTransitionRunKey{}, projectEffectKey{}, projectCorrectionFactKey{}, projectCorrectionActionKey{}, projectCorrectionOperationKey{}, projectRepairSourceKey{}, projectRepairGateStateKey{}} {
		if ctx.Value(key) != nil {
			ctx = context.WithValue(ctx, key, nil)
		}
	}
	return ctx
}
