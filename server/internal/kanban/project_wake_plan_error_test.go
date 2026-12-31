package kanban

import (
	"context"
	"strings"
	"testing"
)

const privateWakeError = "private-plan-error-do-not-forward"

func (f *planWakeFixture) setError(value string) {
	f.t.Helper()
	must(f.t, f.store.UpdateTaskLastError(f.t.Context(), f.id, value), "set task error")
}

func (f *planWakeFixture) errorNotice(reason string) (ProjectDialogMessage, string) {
	f.t.Helper()
	ctx := f.t.Context()
	msg, err := nextProjectDialogMessage(ctx, f.store, f.binds["main"])
	must(f.t, err, "read notice")
	req, ok := projectTaskEventRequestID(msg)
	if !ok || !strings.Contains(msg.Body, "task_id="+f.id+" reason="+reason+" ") ||
		strings.Contains(msg.Body, privateWakeError) || strings.Contains(msg.Body, "private approved plan") {
		f.t.Fatalf("wrong or unredacted notice, expected %s", reason)
	}
	row, err := loadProjectInboxRow(ctx, f.store.db, req)
	must(f.t, err, "original inbox")
	if strings.Contains(row.payloadJSON, privateWakeError) {
		f.t.Fatal("raw task error in event payload")
	}
	return msg, req
}

func (f *planWakeFixture) consumeNotice(reason, value string, hasPlan, blocked bool) {
	f.t.Helper()
	ctx := f.t.Context()
	msg, req := f.errorNotice(reason)
	before := f.modelCalls()
	read := false
	f.next = func(ctx context.Context, r RouterAgentRequest) error {
		if strings.Count(r.Prompt, "task_id="+f.id+" reason="+reason+" ") != 1 || strings.Count(r.Prompt, " reason=") != 1 {
			f.t.Errorf("expected a single current task event with reason %s", reason)
		}
		card := f.queryCard(ctx, r.Tools, f.id)
		if hasPlan && (card.Planning == nil || card.Planning.Blocked != blocked) {
			f.t.Errorf("wrong planning: %+v", card.Planning)
		}
		read = true
		return nil
	}
	must(f.t, f.rs.dispatchProjectDialog(ctx, f.store, f.binds["main"], msg), "consume")
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, req)
	must(f.t, err, "receipt")
	task, err := f.store.GetTask(ctx, f.id)
	must(f.t, err, "task")
	run, err := projectBoundRun(ctx, f.store, f.id)
	must(f.t, err, "verify idle")
	if !read || f.modelCalls() != before+1 || receipt.State != ProjectInboxProcessed || run != nil || task.LastError != value {
		f.t.Fatalf("reason=%s calls=%d receipt=%s error_preserved=%t idle=%t", reason, f.modelCalls()-before, receipt.State, task.LastError == value, run == nil)
	}
	f.t.Logf("reason=%s plan=%t blocked=%t calls=1 receipt=processed error_preserved=true runs=0", reason, hasPlan, blocked)
}

func TestProjectWakePlanErrorFirst(t *testing.T) {
	f := newPlanWake(t)
	f.setError(privateWakeError)
	f.sweep(1)
	f.consumeNotice("task_error", privateWakeError, false, false)
	f.sweep(1)
	f.approve(t, f.propose(f.deps))
	f.sweep(2)
	f.consumeNotice("plan_updated", privateWakeError, true, true)
	f.sweep(2)
	f.finish(0)
	f.sweep(2)
	f.restart()
	f.finish(1)
	f.sweep(3)
	f.consumeNotice("dependencies_ready", privateWakeError, true, false)
	f.sweep(3)
	f.setError(privateWakeError)
	f.restart()
	for range 3 {
		f.sweep(3)
	}
}

func TestProjectWakePlanErrorAfter(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	f.consumeNotice("plan_updated", "", true, true)
	f.sweep(1)
	f.setError(privateWakeError)
	f.sweep(2)
	f.consumeNotice("task_error", privateWakeError, true, true)
	f.sweep(2)
	f.finish(0)
	f.sweep(2)
	f.finish(1)
	f.sweep(3)
	f.consumeNotice("dependencies_ready", privateWakeError, true, false)
	f.sweep(3)
	f.setError(privateWakeError + "2")
	f.sweep(4)
	f.consumeNotice("task_error", privateWakeError+"2", true, false)
	f.sweep(4)
	must(t, f.store.ReopenTask(t.Context(), f.deps[1]), "reopen")
	f.sweep(4)
	f.finish(1)
	f.sweep(5)
	f.consumeNotice("dependencies_ready", privateWakeError+"2", true, false)
	f.sweep(5)
}

func TestProjectWakePlanErrorCleared(t *testing.T) {
	f := newPlanWake(t)
	f.approve(t, f.propose(f.deps))
	f.sweep(1)
	f.consumeNotice("plan_updated", "", true, true)
	f.sweep(1)
	f.setError(privateWakeError)
	f.sweep(2)
	f.consumeNotice("task_error", privateWakeError, true, true)
	f.sweep(2)
	f.setError("")
	f.sweep(2)
	f.restart()
	f.sweep(2)
	f.setError(privateWakeError)
	f.sweep(3)
	f.consumeNotice("task_error", privateWakeError, true, true)
	f.sweep(3)
	f.setError("")
	f.finish(0)
	f.finish(1)
	f.sweep(4)
	f.consumeNotice("dependencies_ready", "", true, false)
	f.sweep(4)
}

func TestProjectWakePlanErrorCoalesced(t *testing.T) {
	f := newPlanWake(t)
	f.setError(privateWakeError)
	f.approve(t, f.propose(f.deps))
	f.finish(0)
	f.finish(1)
	f.sweep(1)
	msg, _ := f.errorNotice("dependencies_ready")
	if !strings.Contains(msg.Body, "task_error") {
		t.Fatal("combined notice lost the new error")
	}
	f.consumeNotice("dependencies_ready", privateWakeError, true, false)
	f.sweep(1)
	f.setError("")
	f.sweep(1)
}

func TestProjectWakePlanErrorGuards(t *testing.T) {
	checkStalePlan(t, true)
}

func TestProjectWakePlanErrorApproval(t *testing.T) {
	for _, mode := range []string{"pending", "unknown", "wrong_actor", "no_effect", "wrong_claim"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanWake(t)
			f.setError(privateWakeError)
			f.sweep(1)
			f.consumeNotice("task_error", privateWakeError, false, false)
			f.sweep(1)
			ask := f.propose(f.deps)
			switch mode {
			case "pending":
			case "unknown":
				claimed := claimResume(t, f.life, ask)
				_, err := f.svc.ResumeApprovedProjectAction(t.Context(), claimed)
				must(t, err, "execute without completion")
			default:
				f.approve(t, ask)
				query := map[string]string{
					"wrong_actor": "UPDATE pending_asks SET decided_user_id='other'",
					"no_effect":   "UPDATE task_events SET payload_json='{}' WHERE type='project_effect'",
					"wrong_claim": "UPDATE project_task_cutover_claims SET state='unknown' WHERE effect_id IN (SELECT json_extract(action_payload_json,'$.action_id') FROM pending_asks)",
				}[mode]
				res, err := f.store.db.Exec(query)
				must(t, err, "invalidate execution")
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					t.Fatalf("changed=%d err=%v", n, err)
				}
			}
			f.sweep(1)
			f.finish(0)
			f.finish(1)
			f.sweep(1)
			f.setError(privateWakeError + "2")
			f.sweep(2)
			msg, _ := f.errorNotice("task_error")
			if strings.Contains(msg.Body, "plan_revision") {
				t.Fatal("unverified plan presented")
			}
			f.consumeNotice("task_error", privateWakeError+"2", mode != "pending", false)
			f.sweep(2)
		})
	}
}
