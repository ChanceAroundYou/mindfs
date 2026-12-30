package kanban

import (
	"context"
	"errors"
	"testing"
)

func TestProjectTransitionReceiptAtomic(t *testing.T) {
	for _, mode := range []string{"pause", "resume", "wrong-run", "effect-fails"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			task := f.tasks["task-a"]
			status, event, initial := StatusPending, "task_paused", StatusRunning
			if mode == "resume" {
				status, event, initial = StatusRunning, "resumed", StatusPending
			}
			_, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, initial, task)
			must(t, err, "initial status")
			effect := projectEffect{action: "action-" + mode, task: task, run: f.runID, kind: "control_run", digest: "digest"}
			if mode == "wrong-run" {
				effect.run = "another-run"
			}
			if mode == "effect-fails" {
				_, err = f.store.db.ExecContext(ctx, `CREATE TRIGGER fail_transition_effect BEFORE INSERT ON task_events WHEN NEW.type='project_effect' BEGIN SELECT RAISE(ABORT,'effect failed'); END`)
				must(t, err, "trigger")
			}
			// An intermediate node retry can update task status with this context;
			// that alone must never produce an action receipt.
			scoped := context.WithValue(ctx, projectTransitionKey{}, projectTransition{effect: effect, event: event})
			must(t, f.store.UpdateTaskStatus(scoped, task, initial, false), "intermediate update")
			var count int
			must(t, f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE id=?`, effect.event().ID).Scan(&count), "count")
			if count != 0 {
				t.Fatal("intermediate status wrote effect")
			}
			_, err = f.svc.setTaskStatus(scoped, f.rootID, task, status, event, "reason", false)
			if mode == "wrong-run" || mode == "effect-fails" {
				if err == nil {
					t.Fatal("expected error")
				}
			} else {
				must(t, err, "transition")
			}
			var events int
			must(t, f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE task_id=? AND type=?`, task, event).Scan(&events), "count transition")
			must(t, f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE id=?`, effect.event().ID).Scan(&count), "count effect")
			if mode == "wrong-run" || mode == "effect-fails" {
				var actual string
				must(t, f.store.db.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", task).Scan(&actual), "check rollback")
				if actual != initial {
					t.Fatalf("task state changed: %s", actual)
				}
				if events != 0 || count != 0 {
					t.Fatalf("partial commit: event=%d effect=%d", events, count)
				}
			} else if events != 1 || count != 1 {
				t.Fatalf("missing atomic receipt: event=%d effect=%d", events, count)
			}
		})
	}
}

func TestProjectTransitionRejectsUnrelatedEvent(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	task := f.tasks["task-a"]
	effect := projectEffect{action: "action", task: task, run: f.runID, kind: "control_run", digest: "digest"}
	scoped := context.WithValue(ctx, projectTransitionKey{}, projectTransition{effect: effect, event: "resumed"})
	_, err := f.svc.setTaskStatus(scoped, f.rootID, task, StatusPending, "task_paused", "reason", false)
	if !errors.Is(err, ErrProjectActionSubmitConflict) {
		t.Fatalf("unrelated event: %v", err)
	}
}

func TestProjectTransitionRecoverOriginalEffect(t *testing.T) {
	for _, mode := range []string{"pause", "resume"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			task := f.tasks["task-a"]
			if mode == "pause" {
				_, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status='running' WHERE id=?`, task)
				must(t, err, "running")
			} else {
				_, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status='pending' WHERE id=?`, task)
				must(t, err, "pending")
				must(t, f.store.AddEvent(ctx, TaskEvent{ID: "initial-pause", TaskID: task, Type: "task_paused", Payload: "{}", CreatedAt: f.store.now()}), "pause event")
				_, err = f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='cancelled',session_key='old-session' WHERE id='node-closeout'`)
				must(t, err, "stopped node")
				f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, task): {done: make(chan struct{})}}
			}
			control := &projectRunControl{Mode: mode, Revision: 1, Reason: "operator request"}
			a := claimResume(t, f.life, f.request(t, "control_run", map[string]any{"control": control}, true))
			result, err := f.svc.ResumeApprovedProjectAction(ctx, a)
			must(t, err, "apply")
			_, err = f.store.db.ExecContext(ctx, `UPDATE project_task_cutover_claims SET state='unknown',evidence_json='',run_id='' WHERE effect_id=?`, result.ActionID)
			must(t, err, "lose settlement")
			_, err = f.life.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted")
			must(t, err, "interrupt")
			old, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read approval")
			must(t, f.svc.ReconcileInterruptedProjectCloseout(ctx, old, a.UserID), "reconcile")
			after, err := f.life.GetTaskApproval(ctx, a.ID)
			must(t, err, "read reconciled")
			if after.Status != PendingAskStatusExecuted {
				t.Fatalf("status %s", after.Status)
			}
			var effects int
			must(t, f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events WHERE id=?`, "project-effect:"+result.ActionID).Scan(&effects), "effect count")
			if effects != 1 {
				t.Fatalf("effects %d", effects)
			}
			if mode == "resume" {
				node, err := f.store.RunflowNodeByID(ctx, "node-closeout")
				must(t, err, "node")
				if node.ExecutionGen != 1 {
					t.Fatalf("replayed retry: %d", node.ExecutionGen)
				}
			}
		})
	}
}

func TestProjectTransitionRejectsRunBeforeEffects(t *testing.T) {
	for _, mode := range []string{"pause", "resume"} {
		t.Run(mode, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			task := f.tasks["task-a"]
			status, event := StatusRunning, "task_paused"
			if mode == "resume" {
				status, event = StatusPending, "resumed"
			}
			_, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, status, task)
			must(t, err, "status")
			effect := projectEffect{action: "wrong-run", task: task, run: "other", kind: "control_run", digest: "digest"}
			scoped := context.WithValue(ctx, projectTransitionKey{}, projectTransition{effect: effect, event: event})
			if mode == "pause" {
				err = f.svc.PauseRunflow(scoped, f.rootID, task, "reason")
			} else {
				_, err = f.svc.Resume(scoped, MoveInput{RootID: f.rootID, TaskID: task, Reason: "reason"})
			}
			if !errors.Is(err, ErrProjectActionSubmitUnknown) {
				t.Fatalf("wrong run: %v", err)
			}
			var got string
			must(t, f.store.db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, task).Scan(&got), "status after")
			if got != status {
				t.Fatalf("status changed: %s", got)
			}
			node, err := f.store.RunflowNodeByID(ctx, "node-closeout")
			must(t, err, "node")
			if node.ExecutionGen != 0 || node.Status != RunflowNodeSuccess {
				t.Fatalf("node changed: %+v", node)
			}
		})
	}
}
