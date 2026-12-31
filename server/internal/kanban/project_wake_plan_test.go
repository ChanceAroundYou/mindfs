package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Only the dependent task has a project wake subscription. No wake on a
// prerequisite can stand in for the dependent's own receipt.
type planWakeFixture struct {
	*lcCloseoutFixture
	t    *testing.T
	id   string
	deps []string
	now  time.Time
}

func newPlanWake(t *testing.T) *planWakeFixture {
	t.Helper()
	f := &lcCloseoutFixture{}
	f.lcDialogActionFixture = nativeDialogFixture(t, "proj_plan_wake", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, f.next(ctx, req)
	})
	user := func() string { return "operator-plan" }
	f.life = NewPendingAskApprovalLifecycle(f.svc, user)
	f.svc.SetApprovalCreator(f.life)
	f.svc.SetApprovalUserProvider(user)
	main := f.binds["main"]
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{ActorID: user(), WorkspaceOwner: true, ProjectID: main.ProjectID, RootPath: f.store.root.RootPath, RootInstance: main.RootInstance, Capability: lcVerifiedReadCap()}})
	c, err := f.svc.CreateBoundProjectTask(t.Context(), CreateTaskInput{RootID: f.rootID, Name: "second prerequisite"}, main)
	must(t, err, "prerequisite")
	id := f.tasks["task-a"]
	now := time.Now().UTC()
	must(t, f.svc.recoverProjectTaskWake(t.Context(), f.store, user(), now), "subscriptions")
	waits, err := f.store.taskWakeRows(t.Context(), user())
	must(t, err, "waits")
	if len(waits) != 3 {
		t.Fatalf("want three native subscriptions, got %d", len(waits))
	}
	for _, w := range waits {
		if w.TaskID != id {
			_, _, err := f.store.ProjectWait().CancelWait(t.Context(), w.waitID, "fixture: independent notification disabled")
			must(t, err, "disable prerequisite wake")
		}
	}
	return &planWakeFixture{f, t, id, []string{f.tasks["task-b"], c.Task.ID}, now}
}

func (f *planWakeFixture) propose(deps []string) PendingAsk {
	f.t.Helper()
	edit := map[string]any{"goal": "private approved plan"}
	if deps != nil {
		edit["depends_on"] = deps
	}
	return f.request(f.t, "manage", manageFields(map[string]any{"op": "update", "edit": edit}), true)
}

func (f *planWakeFixture) sweep(want int) {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	must(f.t, f.svc.sweepTaskWake(f.t.Context(), f.store, f.svc.ApprovalUser(), f.now, nil), "plan sweep")
	var count int
	must(f.t, f.store.db.QueryRow("SELECT count(*) FROM project_wait_wakeups").Scan(&count), "wake count")
	if count != want {
		f.t.Fatalf("dependent wake count=%d want=%d", count, want)
	}
}

func (f *planWakeFixture) finish(i int) {
	f.t.Helper()
	must(f.t, f.store.UpdateTaskStatus(f.t.Context(), f.deps[i], StatusSuccess, true), "complete prerequisite")
}

func (f *planWakeFixture) consume(wantBlocked bool) {
	f.t.Helper()
	ctx, main := f.t.Context(), f.binds["main"]
	msg, err := nextProjectDialogMessage(ctx, f.store, main)
	must(f.t, err, "next message")
	req, ok := projectTaskEventRequestID(msg)
	if !ok || !strings.Contains(msg.Body, "task_id="+f.id+" ") || strings.Contains(msg.Body, "private approved plan") {
		f.t.Fatalf("wrong wake: %s", msg.Body)
	}
	var read bool
	f.next = func(ctx context.Context, r RouterAgentRequest) error {
		for _, tool := range r.Tools {
			if tool.Name != "project_tasks" {
				continue
			}
			raw, err := tool.Handler(ctx, []byte(`{"task":"`+f.id+`"}`))
			if err != nil {
				return err
			}
			var detail struct {
				Items []struct{ Planning *struct{ Blocked bool } }
			}
			if json.Unmarshal([]byte(raw), &detail) != nil || len(detail.Items) != 1 || detail.Items[0].Planning == nil || detail.Items[0].Planning.Blocked != wantBlocked {
				f.t.Errorf("wrong current plan: %s", raw)
			}
			read = true
		}
		return nil
	}
	must(f.t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "consume")
	receipt, err := f.store.ProjectInbox().GetReceipt(ctx, req)
	must(f.t, err, "receipt")
	run, err := projectBoundRun(ctx, f.store, f.id)
	must(f.t, err, "verify idle")
	if !read || receipt.State != ProjectInboxProcessed || run != nil {
		f.t.Fatalf("read=%t receipt=%s run=%v", read, receipt.State, run)
	}
	f.t.Logf("dependent %s, blocked=%t, receipt=%s, runs=0", msg.Body, wantBlocked, receipt.State)
}

func TestProjectWakePlanUpdate(t *testing.T) {
	f := newPlanWake(t)
	f.sweep(0)
	a := f.propose(nil)
	f.sweep(0)
	f.approve(t, a)
	f.sweep(1)
	f.consume(false)
	for range 3 {
		f.sweep(1)
	}
}

func TestProjectWakePlanDependencies(t *testing.T) {
	for _, already := range []bool{false, true} {
		name := "blocked"
		if already {
			name = "ready"
		}
		t.Run(name, func(t *testing.T) {
			f := newPlanWake(t)
			if already {
				f.finish(0)
				f.finish(1)
			}
			f.approve(t, f.propose(f.deps))
			f.sweep(1)
			f.consume(!already)
			f.sweep(1)
			if already {
				f.sweep(1)
				return
			}
			f.finish(0)
			f.sweep(1)
			f.finish(1)
			f.sweep(2)
			f.consume(false)
			for range 3 {
				f.sweep(2)
			}
		})
	}
}

// Approval and dependency completion may both land between consecutive scans.
func TestProjectWakePlanBetweenSweeps(t *testing.T) {
	f := newPlanWake(t)
	f.sweep(0)
	f.approve(t, f.propose(f.deps))
	f.finish(0)
	f.finish(1)
	f.sweep(1)
	f.consume(false)
	f.sweep(1)
}
