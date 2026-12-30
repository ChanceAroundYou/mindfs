package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The worker's manual response is a session event. It neither unblocks the
// dependency nor certifies the work. Only execution occupancy should change.
func TestManualTurnOnParkedNode(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"idle", StatusPending}, {"parallel", StatusRunning}, {"external", StatusRunning},
		{"ready", StatusRunning}, {"requeued", StatusRunning}, {"historical", StatusPending},
		{"unobserved", StatusRunning}, {"manual active", StatusRunning}, {"live sibling", StatusRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			graph := agentGraph("implement", "probe")
			if tc.name == "ready" {
				graph.Edges = nil
			}
			store, svc, run, root := newWorkflowCommentFixture(t, "task-park", "parked-run", graph)
			svc.SetSessionRunningProbe(func(string) bool { return false })
			row := startWorkflowAgentNode(t, store, run.ID, "implement", "manual")
			out := map[string]any{"outcome": "blocked", "reason": "awaiting input"}
			_, err := svc.finishWorkflowNodeAttempt(ctx, store, run, graph.Nodes[0], row, RunflowNodePending, WorkflowEventNodeBlocked, out, "awaiting input")
			must(t, err, "park worker")
			if !svc.BeginOutOfBandSessionTurn(ctx, root.ID, row.SessionKey) {
				t.Fatal("manual turn did not start")
			}
			switch tc.name {
			case "unobserved":
				svc.SetSessionRunningProbe(nil)
			case "live sibling":
				svc.SetSessionRunningProbe(func(key string) bool { return key == "manual" })
			case "parallel":
				startWorkflowAgentNode(t, store, run.ID, "probe", "other")
			case "external":
				must(t, svc.RegisterStopScopeExternalJob(ctx, StopScopeExternalJobRecord{JobID: "job", TaskID: run.TaskID, RootID: root.ID, RunID: run.ID}), "external job")
			case "requeued":
				_, won, err := store.ClaimRunflowNode(ctx, RunflowNode{ID: "probe-claim", RunID: run.ID, NodeID: "probe", Status: RunflowNodePending})
				if err != nil || !won {
					t.Fatalf("claim %v %v", won, err)
				}
			}
			if tc.name == "manual active" || tc.name == "live sibling" {
				if tc.name == "live sibling" {
					must(t, NewRouterStore(store.db).ClearOutOfBand(ctx, run.TaskID), "clear marker")
				}
				_, err = svc.taskHealthSweep(ctx, root.ID, time.Now())
				must(t, err, "sweep")
			} else if tc.name == "historical" {
				// Legacy settlement already cleared its manual-turn marker.
				must(t, NewRouterStore(store.db).ClearOutOfBand(ctx, run.TaskID), "clear old marker")
				_, err = svc.taskHealthSweep(ctx, root.ID, time.Now())
				must(t, err, "health sweep")
			} else {
				ok, err := svc.SettleSessionTurn(ctx, root.ID, TurnSettledInput{SessionKey: row.SessionKey, TurnID: "turn", Excerpt: "work complete"})
				if err != nil || !ok {
					t.Fatalf("settlement %v %v", ok, err)
				}
			}
			task, err := store.GetTask(ctx, run.TaskID)
			must(t, err, "task")
			if task.Status != tc.want {
				t.Errorf("status %s want %s", task.Status, tc.want)
			}
			after, err := store.RunflowNodeByID(ctx, row.ID)
			must(t, err, "worker")
			if after.Status != RunflowNodePending || after.Output["outcome"] != "blocked" || after.ExecutionGen != row.ExecutionGen {
				t.Fatal("manual turn changed workflow result")
			}
			if tc.name == "idle" {
				info := projectTaskExecutionSummaries(ctx, store, []Task{task}, "user")[task.ID]
				if info["execution_state"] != "blocked" {
					t.Errorf("blocked worker looks queued: %+v", info)
				}
				if _, e := svc.preflightProjectRepair(ctx, root.ID, task.ID, run.ID, row.ID, "handoff"); e != nil {
					t.Errorf("preflight: %v", e)
				}
			}
		})
	}
}

func TestParkedGraphEditPreflightMatchesCommit(t *testing.T) {
	ctx := t.Context()
	store, _, run, root := newWorkflowCommentFixture(t, "park-edit-task", "park-edit-run", agentGraph("implement", "probe"))
	row := startWorkflowAgentNode(t, store, run.ID, "implement", "manual")
	must(t, store.FinishRunflowNode(ctx, row, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "no input"}, time.Now(), WorkflowEventNodeBlocked, nil), "park")
	task, err := store.GetTask(ctx, run.TaskID)
	must(t, err, "task")
	for _, structural := range []bool{true, false} {
		fresh, err := store.RunflowByID(ctx, run.ID)
		must(t, err, "run")
		graph := cloneGraph(fresh.Graph)
		params := graph.Nodes[0].Params
		params["agent"] = "codex"
		params["model"] = "gpt-5.5"
		params["effort"] = "high"
		if structural {
			params["prompt"] = "different task"
		}
		cmd := &projectRunControl{Mode: "edit", Revision: fresh.Revision, Reason: "next attempt", Graph: &graph}
		_, preflight := projectRunControlStamp(ctx, store, task, fresh, cmd, root.ID)
		commit := store.EditRunflowGraph(ctx, run.ID, fresh.Revision, graph)
		if structural {
			if !errors.Is(preflight, ErrFrozenNodeEdit) || !errors.Is(commit, ErrFrozenNodeEdit) {
				t.Errorf("structural edit: %v / %v", preflight, commit)
			}
			continue
		}
		if preflight != nil || commit != nil {
			t.Fatalf("profile edit: %v / %v", preflight, commit)
		}
		updated, err := store.RunflowByID(ctx, run.ID)
		must(t, err, "updated graph")
		if updated.Graph.Nodes[0].Params["effort"] != "high" || updated.Revision != fresh.Revision+1 {
			t.Fatal("profile was not saved")
		}
		after, err := store.RunflowNodeByID(ctx, row.ID)
		must(t, err, "parked worker")
		if after.ExecutionGen != row.ExecutionGen || after.Output["outcome"] != "blocked" {
			t.Fatal("configuration edit restarted the node")
		}
	}
}

func TestManualTurnOnParkedWorkflowContinuesOnce(t *testing.T) {
	ctx := t.Context()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-park", "run-park", agentGraph("implement", "probe"))
	svc.SetSessionRunningProbe(func(string) bool { return false })
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	row := startWorkflowAgentNode(t, store, run.ID, "implement", "wf-attempt-session")
	_, err := svc.finishWorkflowNodeAttempt(ctx, store, run, run.Graph.Nodes[0], row, RunflowNodePending, WorkflowEventNodeBlocked, map[string]any{"outcome": "blocked", "reason": "needs input"}, "needs input")
	must(t, err, "blocked")
	if !svc.BeginOutOfBandSessionTurn(ctx, root.ID, row.SessionKey) {
		t.Fatal("manual turn")
	}
	in := TurnSettledInput{SessionKey: row.SessionKey, TurnID: "turn", Excerpt: "done"}
	for i := 0; i < 2; i++ {
		ok, err := svc.SettleSessionTurn(ctx, root.ID, in)
		if err != nil || ok != (i == 0) {
			t.Fatalf("settled %d: %v %v", i, ok, err)
		}
	}
	if runner.runCalls != 0 {
		t.Fatal("settlement scheduled work")
	}
	fresh, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "run")
	graph := cloneGraph(fresh.Graph)
	graph.Nodes[0].Params["agent"] = "codex"
	graph.Nodes[0].Params["model"] = "gpt-5.5"
	graph.Nodes[0].Params["effort"] = "high"
	_, err = svc.EditRunflowGraph(ctx, root.ID, run.TaskID, fresh.Revision, graph)
	must(t, err, "profile edit")
	must(t, svc.WaitRunflowIdle(ctx, root.ID, run.TaskID), "edit wake")
	if runner.runCalls != 0 {
		t.Fatal("configuration edit reran the experiment")
	}
	fresh, err = store.RunflowByID(ctx, run.ID)
	must(t, err, "updated run")
	// Checking unfinished work cannot substitute for the planned probe.
	must(t, projectReviewSchema(ctx, store), "reviews")
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at)
 VALUES('early-review',?,?,'running','{}','{}',?,?,?)`, run.TaskID, run.ID, fresh.Revision, fresh.GraphHash, time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "review starts")
	if _, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "handoff only"); err == nil {
		t.Fatal("overlapped running review")
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='unknown' WHERE action_id='early-review'`)
	must(t, err, "unknown review")
	if _, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "handoff only"); err == nil {
		t.Fatal("ignored unknown review")
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='failed' WHERE action_id='early-review'`)
	must(t, err, "review ends")
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_review_verdicts(action_id,verdict_json) VALUES('early-review','{"verdict":"uncertain","mixed":true,"evidence_version":1}')`)
	must(t, err, "mixed verdict")
	args := projectCloseoutArgs{TaskID: run.TaskID, RunID: run.ID, Instruction: "handoff only"}
	must(t, applyCloseoutDefaults(ctx, svc, store, "request_repair", &args), "resolve original node")
	if args.NodeRunID != row.ID || args.RepairSource != nil {
		t.Fatal("mixed review was used as a repair source")
	}
	_, current, _, err := checkProjectCloseout(ctx, svc, store, root.ID, "request_repair", args)
	must(t, err, "project tool preflight")
	parked, err := store.RunflowNodeByID(ctx, row.ID)
	must(t, err, "current attempt")
	for _, operation := range []string{"send", "resume"} {
		other := context.WithValue(ctx, projectCorrectionOperationKey{}, operation)
		if err := preflightProjectRepairFact(other, store, current, parked, nil); !errors.Is(err, errProjectRepairNoNewFact) {
			t.Fatalf("unexpected %s permit: %v", operation, err)
		}
	}
	_, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "handoff only")
	must(t, err, "explicit continuation")
	must(t, svc.WaitRunflowIdle(ctx, root.ID, run.TaskID), "driver")
	if len(runner.execs) != 2 || runner.execs[0].Node.ID != "implement" || runner.execs[1].Node.ID != "probe" {
		t.Fatalf("expected implement followed by probe, got %+v", runner.execs)
	}
	var status string
	must(t, store.db.QueryRowContext(ctx, `SELECT status FROM project_delivery_reviews WHERE action_id='early-review'`).Scan(&status), "preserved review")
	if status != "failed" {
		t.Fatalf("rewrote failed review: %s", status)
	}
	if _, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "handoff only"); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("repeated continuation: %v", err)
	}
	if got := runner.execs[0].Profile; got.Agent != "codex" || got.Model != "gpt-5.5" || got.Effort != "high" {
		t.Errorf("incorrect next profile: %+v", got)
	}
}

func TestParkedReviewOwnerDecision(t *testing.T) {
	ctx := t.Context()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-park", "run-park", agentGraph("implement"))
	must(t, projectReviewSchema(ctx, store), "reviews")
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at)
 VALUES('early-review',?,?,'failed','{}','{}',?,?,?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "failed review")
	for _, outcome := range []string{"block", "repair", "supplement"} {
		must(t, store.AddEvent(ctx, TaskEvent{ID: outcome, TaskID: run.TaskID, Type: "project_effect", Payload: `{"run_id":"run-park","owner_outcome":"` + outcome + `"}`, CreatedAt: time.Now()}), "owner decision")
		tx, err := store.db.BeginTx(ctx, nil)
		must(t, err, "check guard")
		err = guardUnsourcedReviewRepairTx(ctx, tx, run, true)
		must(t, tx.Rollback(), "rollback")
		if outcome == "supplement" && err != nil || outcome != "supplement" && !errors.Is(err, errProjectRepairNoNewFact) {
			t.Fatalf("owner %s: %v", outcome, err)
		}
	}
}
