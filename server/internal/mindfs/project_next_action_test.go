package mindfs

import (
	"testing"
	"time"
)

func TestProjectNodeActionAfterBlocked(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	f.svc.SetSessionRunningProbe(func(string) bool { return false })
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "row")
	row.Status = RunflowNodePending
	row.SessionKey = "worker"
	row.FinishedAt = time.Now().UTC()
	row.Output = map[string]any{"outcome": "blocked", "reason": "waiting for handoff"}
	must(t, f.store.UpsertRunflowNode(ctx, row), "blocked")
	read := func() map[string]any {
		task, e := f.store.GetTask(ctx, id)
		must(t, e, "task")
		progress := projectTaskExecutionSummaries(ctx, f.store, []Task{task}, f.svc.ApprovalUser())[id]
		return projectTaskSummary(ctx, f.svc, f.store, task, progress, map[string]any{})
	}
	_, err = f.store.db.Exec(`CREATE TRIGGER readonly_summary BEFORE INSERT ON runflow_events BEGIN SELECT RAISE(ABORT,'summary must not write'); END`)
	must(t, err, "no speculative writes")
	if s := read(); s["next_action"] != "project_request_repair" || s["continuations"] == nil {
		t.Fatalf("no actionable handoff: %+v", s)
	}
	must(t, f.store.AddEvent(ctx, TaskEvent{ID: "prior-repair-effect", TaskID: id, Type: "project_effect", Payload: `{"kind":"request_repair","run_id":"` + f.runID + `"}`, CreatedAt: time.Now().UTC()}), "prior repair effect")
	if s := read(); s["continuations"] != nil || s["next_action"] != "inspect_nodes" {
		t.Fatalf("prior correction was suggested again: %+v", s)
	} else if blockers, ok := s["continuation_blockers"].([]projectContinuationBlocker); !ok || len(blockers) != 1 || blockers[0].Reason != "new_fact_required" {
		t.Fatalf("missing safe blocker summary: %+v", s["continuation_blockers"])
	}
	row.Output["outcome"] = "silent"
	must(t, f.store.UpsertRunflowNode(ctx, row), "silent")
	if s := read(); s["continuations"] != nil || s["next_action"] == "project_request_repair" {
		t.Fatalf("silent accepted: %+v", s)
	}
}

func TestProjectHistoricalOccupancy(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	r, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "run")
	r.NodeStates = map[string]string{"build": RunflowNodeSuccess}
	must(t, f.store.SaveRunflow(ctx, r), "complete first run")
	must(t, f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "next", TaskID: id, Revision: 1, Graph: r.Graph}), "next run")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET status='running' WHERE id='node-closeout'")
	must(t, err, "late activity")
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "card")
	progress := projectTaskExecutionSummaries(ctx, f.store, []Task{task}, f.svc.ApprovalUser())[id]
	if progress["prior_run_active"] != true || progress["execution_state"] == "running" {
		t.Fatalf("history mixed with current: %v", progress)
	}
	if name, _ := projectTaskAdvice(progress, "ready", false); name != "inspect_nodes" {
		t.Fatal(name)
	}
	activeNode := RunflowNode{ID: "new-attempt", RunID: "next", NodeID: "build", Status: RunflowNodePending, SessionKey: "worker", FinishedAt: time.Now().UTC(), Output: map[string]any{"outcome": "blocked", "reason": "needs input"}}
	must(t, f.store.UpsertRunflowNode(ctx, activeNode), "new attempt")
	if _, err = f.svc.preflightProjectRepair(ctx, f.rootID, id, "next", activeNode.ID, "continue"); err == nil {
		t.Fatal("ignored active prior run")
	}
	tx, err := f.store.db.BeginTx(ctx, nil)
	must(t, err, "tx")
	if err = guardOtherRunningRuns(ctx, tx, &Runflow{ID: "next", TaskID: id}); err == nil {
		t.Fatal("writer ignored old run")
	}
	must(t, tx.Rollback(), "rollback")
	if active, err := f.store.TaskHasRunningWorkflowNode(ctx, id); !active || err != nil {
		t.Fatal("lost older worker guard", err)
	}
}
