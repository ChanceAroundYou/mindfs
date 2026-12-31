package kanban

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// The inbox row is immutable. Only a card that survived the final projection
// may advance the acknowledged facts, even when its sibling ran normally.
func TestProjectWakePlanErrorStale(t *testing.T) {
	for _, mode := range []string{"cleared", "changed", "mixed", "old_plan", "old_error"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanWake(t)
			ctx, main := t.Context(), f.binds["main"]
			count := 0
			if mode == "old_error" {
				f.setError(privateWakeError)
				f.sweep(1)
				f.consumeNotice("task_error", privateWakeError, false, false)
				f.sweep(1)
				count++
			}
			f.approve(t, f.propose(f.deps))
			reason := "plan_updated"
			if mode == "old_plan" {
				f.sweep(1)
				f.consumeNotice(reason, "", true, true)
				f.sweep(1)
				reason = "task_error"
				count++
			}
			f.setError(privateWakeError)
			other := ""
			wantCalls := 0
			if mode == "mixed" {
				sibling, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "independent"}, main)
				must(t, err, "independent")
				wantCalls = 1
				other = "task_id=" + sibling.Task.ID + " reason=task_error"
				must(t, f.store.UpdateTaskLastError(ctx, sibling.Task.ID, "independent"), "other error")
				count++
			}
			count++
			f.sweep(count)
			msg, old := f.errorNotice(reason)
			value := ""
			if mode == "changed" || mode == "old_error" {
				value = privateWakeError + "2"
			}
			f.setError(value)
			err := f.svc.consumeProjectedDialogReceipt(ctx, main, msg, old, "dialog:"+msg.ID, msg.Body)
			if !errors.Is(err, errProjectProjectionChanged) {
				t.Fatalf("stale projection consumed: %v", err)
			}
			before := f.modelCalls()
			f.next = func(_ context.Context, req RouterAgentRequest) error {
				if other == "" || !strings.Contains(req.Prompt, other) || strings.Contains(req.Prompt, "task_id="+f.id+" reason=") {
					t.Error("wrong card reached the model")
				}
				return nil
			}
			must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "dispatch stale item")
			receipt, err := f.store.ProjectInbox().GetReceipt(ctx, old)
			must(t, err, "receipt")
			skipped := receipt.ProcessEvidence == projectTaskEventSkippedEvidence(msg.ID)
			if receipt.State != ProjectInboxProcessed || skipped != (other == "") || f.modelCalls()-before != wantCalls {
				t.Fatalf("mixed=%t skipped=%t calls=%d", other != "", skipped, f.modelCalls()-before)
			}
			f.restart()
			f.sweep(count)
			if mode != "old_plan" {
				count++
				f.sweep(count)
				next, req := f.errorNotice("plan_updated")
				if req == old || other != "" && strings.Contains(next.Body, other) || strings.Contains(next.Body, "task_error") != (value != "") {
					t.Fatal("wrong new notice")
				}
				f.consumeNotice("plan_updated", value, true, true)
			}
			for range 3 {
				f.sweep(count)
			}
		})
	}
}

func TestProjectWakePlanErrorUnknown(t *testing.T) {
	f := newPlanWake(t)
	ctx, main := t.Context(), f.binds["main"]
	f.setError(privateWakeError)
	f.approve(t, f.propose(f.deps[:1]))
	f.sweep(1)
	msg, old := f.errorNotice("plan_updated")
	f.next = func(context.Context, RouterAgentRequest) error { return nil }
	result, err := f.rs.runBoundDialogTurn(ctx, main, msg, 0)
	must(t, err, "original turn")
	f.setError(privateWakeError + "2")
	f.approve(t, f.propose(f.deps))
	f.finish(0)
	f.finish(1)
	f.setError(privateWakeError + "3")
	f.restart()
	before := f.modelCalls()
	for range 3 {
		f.sweep(1)
	}
	f.checkUnknownCard()
	r, err := f.store.ProjectInbox().GetReceipt(ctx, old)
	if err != nil || r.State != ProjectInboxConsumed || r.TurnID != result.Turn.TurnID || before != f.modelCalls() {
		t.Fatalf("original claim changed: %+v %v", r, err)
	}
	must(t, confirmProjectTaskEventProcessed(ctx, f.store, main, msg, result), "confirm original turn")
	f.sweep(1)
	f.sweep(2)
	next, req := f.errorNotice("dependencies_ready")
	if req == old || !strings.Contains(next.Body, "plan_revision=2") || !strings.Contains(next.Body, "task_error") {
		t.Fatal("newest facts missing")
	}
	f.consumeNotice("dependencies_ready", privateWakeError+"3", true, false)
	for range 3 {
		f.sweep(2)
	}
	if f.modelCalls()-before != 1 {
		t.Fatalf("calls=%d", f.modelCalls()-before)
	}
	t.Log("original confirmed, latest revision=2 readiness + task_error calls=1, runs=0")
}

func TestProjectWakePlanErrorConcurrent(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	f.consumeNotice("plan_updated", "", true, true)
	f.sweep(1)
	f.setError(privateWakeError)
	ctx, user := t.Context(), f.svc.ApprovalUser()
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() {
			if err := f.svc.sweepTaskWake(ctx, f.store, user, f.now, nil); err != nil {
				t.Errorf("concurrent sweep: %v", err)
			}
		})
	}
	group.Wait()
	f.restart()
	f.sweep(2)
	f.consumeNotice("task_error", privateWakeError, true, true)
	f.sweep(2)
	f.sweep(2)
}

func TestProjectWakePlanErrorBeforePost(t *testing.T) {
	for _, mode := range []string{"changed", "cleared"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanWake(t)
			f.approve(t, f.propose(f.deps))
			f.sweep(1)
			f.consumeNotice("plan_updated", "", true, true)
			f.sweep(1)
			f.setError(privateWakeError)
			check := f.interruptPlanPost()
			value := ""
			if mode == "changed" {
				value = privateWakeError + "2"
			}
			f.setError(value)
			check()
			f.restart()
			f.sweep(2)
			if mode == "changed" {
				f.sweep(3)
				f.consumeNotice("task_error", value, true, true)
				f.sweep(3)
			} else {
				f.sweep(2)
				f.sweep(2)
			}
		})
	}
}

// Only an original, standalone exceptional event may finish its turn during
// archive. A combined version can have the same task_error reason.
func TestProjectWakePlanErrorInFlight(t *testing.T) {
	for _, mode := range []string{"plan_arrives", "error_changes", "archive_combined", "archive_standalone"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanWake(t)
			ctx, main := t.Context(), f.binds["main"]
			count := 1
			if mode == "archive_combined" {
				f.approve(t, f.propose(f.deps))
				f.sweep(1)
				f.consumeNotice("plan_updated", "", true, true)
				f.sweep(1)
				count++
			}
			f.setError(privateWakeError)
			f.sweep(count)
			msg, req := f.errorNotice("task_error")
			switch mode {
			case "plan_arrives":
				f.approve(t, f.propose(f.deps))
				f.finish(0)
				f.finish(1)
			case "error_changes":
				f.setError(privateWakeError + "2")
			default:
				must(t, f.store.UpdateTaskStatus(ctx, f.id, StatusSuccess, true), "complete")
				_, err := f.svc.ArchiveTask(ctx, ArchiveTaskInput{RootID: f.rootID, TaskID: f.id, Archived: true})
				must(t, err, "archive")
				row, err := loadProjectInboxRow(ctx, f.store.db, req)
				must(t, err, "inbox")
				p, err := parseProjectTaskEventPayload(row.payloadJSON)
				must(t, err, "payload")
				events, err := projectTaskEventProjectionFor(ctx, f.store.db, f.rootID, f.svc.ApprovalUser(), "other-request", p.Events)
				if err != nil || len(events) != 0 {
					t.Fatalf("unrelated request retained event: %v %+v", err, events)
				}
			}
			before := f.modelCalls()
			f.next = func(context.Context, RouterAgentRequest) error { return nil }
			must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "dispatch")
			receipt, err := f.store.ProjectInbox().GetReceipt(ctx, req)
			must(t, err, "receipt")
			wantCalls, wantEvidence := 0, projectTaskEventSkippedEvidence(msg.ID)
			if mode == "archive_standalone" {
				wantCalls, wantEvidence = 1, projectTaskEventEvidence(msg.ID)
			}
			if receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != wantEvidence || f.modelCalls()-before != wantCalls {
				t.Fatalf("calls=%d evidence=%s", f.modelCalls()-before, receipt.ProcessEvidence)
			}
			f.sweep(count)
			switch mode {
			case "plan_arrives":
				count++
				f.sweep(count)
				f.consumeNotice("dependencies_ready", privateWakeError, true, false)
			case "error_changes":
				count++
				f.sweep(count)
				f.consumeNotice("task_error", privateWakeError+"2", false, false)
			}
			f.sweep(count)
			f.sweep(count)
		})
	}
}
