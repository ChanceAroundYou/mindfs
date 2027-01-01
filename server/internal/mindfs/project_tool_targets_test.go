package mindfs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectWorkflowByNumberReplaysOneRun(t *testing.T) {
	var f *lcDialogActionFixture
	var number string
	var first, replay lcActionToolReply
	var firstErr, replayErr, changedErr, ambiguousErr error
	f = newLCDialogActionFixture(t, "project_short_action", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		args := lcNotifyActionArgs(0, f.tasks["task-a"], "once")
		delete(args, "action_seq")
		args["task"] = number
		_, ambiguousErr = lcInvokeActionTool(ctx, tool, args)
		delete(args, "task_id")
		first, firstErr = lcInvokeActionTool(ctx, tool, args)
		args["task"] = f.tasks["task-a"]
		replay, replayErr = lcInvokeActionTool(ctx, tool, args)
		args["graph"] = lcNotifyActionArgs(0, "", "different")["graph"]
		_, changedErr = lcInvokeActionTool(ctx, tool, args)
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	f.switchTaskToProject(t, "task-a")
	f.registerPilot(t, "task-a", 2)
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task number")
	number = fmt.Sprintf("#%d", task.TaskNumber)
	msg := f.postMessage(t, "short-action", "执行此任务")
	id := f.mustAuthorizeDialogAction(t, msg.ID, projectAutoSeq(task.ID))
	f.serveProjectDialog(t, msg)
	if firstErr != nil || replayErr != nil || ambiguousErr == nil || !errors.Is(changedErr, ErrProjectActionSubmitConflict) || !first.Started || first.ActionID != id || replay.RunID != first.RunID {
		t.Fatalf("first=%+v replay=%+v errors %v / %v / %v / %v", first, replay, firstErr, replayErr, ambiguousErr, changedErr)
	}
	runs, err := f.store.ListRunflowsForTask(t.Context(), task.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %d error %v", len(runs), err)
	}
}

func TestProjectBoundRunRefusesOrphanHistory(t *testing.T) {
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	run, err := projectBoundRun(t.Context(), f.store, id)
	if err != nil || run == nil || run.ID != f.runID {
		t.Fatalf("initial run: %v %v", run, err)
	}
	_, err = f.store.db.Exec("DELETE FROM task_execution_engines WHERE task_id=?", id)
	must(t, err, "orphan bound run")
	if r, err := projectBoundRun(t.Context(), f.store, id); r != nil || !errors.Is(err, ErrProjectCutoverTargetMismatch) {
		t.Fatalf("unbound run=%v %v", r, err)
	}
}

func TestProjectObservedRunMustNotDrift(t *testing.T) {
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	turn := &ProjectContextTurn{}
	ctx := WithProjectContextTurn(t.Context(), turn)
	for _, test := range []struct {
		run      string
		revision int
	}{{"old-run", 1}, {f.runID, 0}, {"", 0}} {
		turn.observeProjectRun(id, map[string]any{"run_state": "current", "run_id": test.run, "revision": test.revision})
		a := projectCloseoutArgs{TaskID: id}
		if err := applyCloseoutDefaults(ctx, f.svc, f.store, "complete_task", &a); !errors.Is(err, ErrProjectCutoverTargetMismatch) {
			t.Errorf("accepted drift from %+v: %v", test, err)
		}
	}
}

func TestProjectSummaryIsReadOnlyAndVersioned(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	tieredReviewRow(t, f, "orphan", id, f.runID, "running", 1, `[]`, "")
	check := func(want string) {
		t.Helper()
		task, err := f.store.GetTask(ctx, id)
		must(t, err, "task")
		progress := projectTaskExecutionSummaries(ctx, f.store, []Task{task}, f.svc.ApprovalUser())[id]
		summary := projectTaskSummary(ctx, f.svc, f.store, task, progress, map[string]any{})
		brief := f.store.ProjectReviewSummaries(ctx, []string{id})[id]
		state, ok := summary["review"].(map[string]any)
		if !ok || state["state"] != want || brief == nil || brief.State != want || summary["next_action"] == "project_complete_task" {
			t.Fatalf("want %s, batch=%+v summary=%+v progress=%+v", want, brief, summary, progress)
		}
	}
	check("review_unknown")
	var status string
	must(t, f.store.db.QueryRow("SELECT status FROM project_delivery_reviews WHERE action_id='orphan'").Scan(&status), "check receipt")
	if status != "running" {
		t.Fatal("query settled orphan")
	}
	_, err := f.store.db.Exec("UPDATE project_delivery_reviews SET status='passed',run_revision=99 WHERE action_id='orphan'")
	must(t, err, "old receipt")
	check("review_stale")
}

func TestProjectOrdinaryWorkspaceReadHint(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	_, err = f.store.db.ExecContext(ctx, "UPDATE runflows SET workflow_id=? WHERE id=?", WorkflowBuiltInID, f.runID)
	must(t, err, "ordinary workflow")
	progress := projectTaskExecutionSummaries(ctx, f.store, []Task{task}, f.svc.ApprovalUser())[id]
	check := func(want bool) {
		t.Helper()
		summary := projectTaskSummary(ctx, f.svc, f.store, task, progress, map[string]any{})
		_, shown := summary["task_workspace"]
		if shown != want {
			t.Fatalf("unexpected workspace guidance: %+v", summary)
		}
	}
	check(true)
	task.CreateWorktree = true
	check(false)
	task.CreateWorktree, task.WorktreeBuilt = false, true
	check(false)
	task.WorktreeBuilt, task.WorktreeBranch = false, "reserved"
	check(false)
	task.WorktreeBranch, task.WorktreePath = "", "other"
	check(false)
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_record_acceptance" && strings.Contains(tool.Description, "仅提交 owner_decision 时") && strings.Contains(tool.Description, "无 snapshot 不得自行构造") {
				return nil
			}
		}
		return errors.New("missing conditional acceptance snapshot instructions")
	}
	f.postAndServe(t, "conditional-owner", "inspect acceptance")
}

func TestProjectScheduleRejectsPastTimeWithClock(t *testing.T) {
	_, err := projectExtraStamp(t.Context(), nil, nil, "schedule_check", Task{}, nil, projectCloseoutArgs{At: "2020-01-01T01:47:00+08:00"})
	if err == nil || !strings.Contains(err.Error(), "server time ") {
		t.Fatalf("missing clock in past-time error: %v", err)
	}
	_, stamp, _ := strings.Cut(err.Error(), "server time ")
	stamp, _, _ = strings.Cut(stamp, ")")
	now, err := time.Parse(time.RFC3339, stamp)
	if err != nil || !strings.HasSuffix(stamp, "Z") || time.Since(now) > time.Minute {
		t.Fatalf("invalid UTC clock %q: %v", stamp, err)
	}
}
