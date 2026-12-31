package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectWakeParkedInterruptedBatch(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	sibling, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "independent", Input: "other"})
	must(t, err, "second card")
	other := sibling.Task.ID
	f.bindTask(other, 1)
	gen := lcControlToProject(t, f, other)
	_, err = f.svc.ProjectPilotRegister(f.ctx, f.root, other, gen, "operator", time.Hour)
	must(t, err, "other pilot")
	f.sweepOK()
	parkProjectAttempt(t, f, id, 7, "blocked")
	parkProjectAttempt(t, f, other, 1, "blocked")
	f.sweepOK()
	request := f.requestFor(id)
	if request == "" || request != f.requestFor(other) {
		t.Fatalf("not batched: %s %s", request, f.requestFor(other))
	}
	f.restart()
	lcWakeControl(t, f, id, StatusPending, "task_paused")
	var seen string
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(_ context.Context, req RouterAgentRequest) { seen = req.Prompt }
	})
	f.process(request)
	if strings.Contains(seen, "task_id="+id+" reason=node_parked") || !strings.Contains(seen, "task_id="+other+" reason=node_parked") {
		t.Fatalf("stale or missing events: %s", seen)
	}
	f.advance(time.Minute)
	f.sweepOK()
	f.sweepOK()
	if len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
		t.Fatal("paused card redelivered")
	}
}

func TestProjectWakeParkedUnknownAfterCrash(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	parkProjectAttempt(t, f, id, 7, "blocked")
	f.sweepOK()
	req := f.requestFor(id)
	f.agent.set(func(a *lcTaskEventAgent) { a.fail = errors.New("interrupted after consume") })
	msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
	must(t, err, "pending message")
	if err = f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, msg); err == nil {
		t.Fatal("missing interruption")
	}
	if f.receipt(req).State != ProjectInboxConsumed {
		t.Fatal("execution outcome was inferred")
	}
	f.restart()
	for range 3 {
		f.advance(10 * time.Minute)
		f.sweepOK()
	}
	if f.receipt(req).State != ProjectInboxConsumed || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
		t.Fatal("unknown event replayed")
	}
	task, err := f.e.store.GetTask(f.ctx, id)
	must(t, err, "card")
	progress := projectTaskExecutionSummaries(f.ctx, f.e.store, []Task{task}, f.svc.ApprovalUser())[id]
	s := projectTaskSummary(f.ctx, f.svc, f.e.store, task, progress, map[string]any{})
	if s["blocked_reason"] != "wake_consumed_unconfirmed" || s["continuations"] != nil || s["wait_sources"] != nil {
		t.Fatalf("unresolved event hidden: %+v", s)
	}
	if c, ok := f.claimFor(id, req); !ok || c.state != ProjectCutoverClaimClaimed {
		t.Fatalf("lost original claim %+v", c)
	}
}

func TestProjectWakeParkedRevalidateBeforePost(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	n := parkProjectAttempt(t, f, id, 7, "blocked")
	store := f.e.store
	must(t, store.ProjectInbox().ensureSchema(), "schema")
	_, err := store.db.Exec("CREATE TRIGGER abort_parked BEFORE INSERT ON project_inbox_messages BEGIN SELECT RAISE(ABORT,'interrupted before post'); END")
	must(t, err, "interrupt")
	if err = f.sweep(); err == nil || !strings.Contains(err.Error(), "interrupted before post") {
		t.Fatalf("wrong interrupt: %v", err)
	}
	rows := lcWakeProjectRows(t, f, id)
	if len(rows) != 1 || rows[0].request == "" {
		t.Fatal("missing claim")
	}
	_, _, err = f.svc.taskWakeFact(f.ctx, store, &rows[0], f.now)
	must(t, err, "read original")
	_, err = store.db.Exec("DROP TRIGGER abort_parked; UPDATE runflow_nodes SET status='success' WHERE id=?", n.ID)
	must(t, err, "same gen drift")
	tx, err := store.db.Begin()
	must(t, err, "begin")
	check := checkProjectWakeDelivery(f.ctx, tx, rows, rows[0].request)
	must(t, tx.Rollback(), "rollback")
	if !errors.Is(check, ErrProjectCutoverTargetMismatch) {
		t.Fatalf("stale post: %v", check)
	}
	f.restart()
	for range 3 {
		f.advance(time.Minute)
		f.sweepOK()
	}
	if msgs := f.messages(); len(msgs) != 1 || !strings.Contains(msgs[0].Body, "reason=review") || f.requestFor(id) == rows[0].request {
		t.Fatalf("missing latest fact: %+v", msgs)
	}
}

func TestProjectWakeNoCrossCardStarvation(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	sibling, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "affected", Input: "other"})
	must(t, err, "second card")
	other := sibling.Task.ID
	f.bindTask(other, 1)
	gen := lcControlToProject(t, f, other)
	_, err = f.svc.ProjectPilotRegister(f.ctx, f.root, other, gen, "operator", time.Hour)
	must(t, err, "other pilot")
	store := f.e.store
	must(t, store.ProjectWait().ensure(), "schema")
	// The generated id is opaque. Bind it via a temporary test-only table.
	_, err = store.db.Exec("CREATE TEMP TABLE blocked_task AS SELECT id FROM tasks WHERE id=?", other)
	must(t, err, "bad card")
	_, err = store.db.Exec(`CREATE TEMP TRIGGER fail_one BEFORE INSERT ON project_wait_conditions
 WHEN NEW.source_id IN (SELECT id FROM blocked_task) BEGIN SELECT RAISE(ABORT,'bad registration'); END`)
	must(t, err, "fault")
	parkProjectAttempt(t, f, id, 7, "blocked")
	if err = f.sweep(); err == nil || !strings.Contains(err.Error(), "bad registration") {
		t.Fatalf("expected bad registration: %v", err)
	}
	if f.requestFor(id) == "" || len(f.messages()) != 1 {
		t.Fatal("unrelated recovery error blocked delivery")
	}
	f.process(f.requestFor(id))
}

func TestProjectWakeParkedDriftDuringPrompt(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	n := parkProjectAttempt(t, f, id, 7, "blocked")
	f.sweepOK()
	request := f.requestFor(id)
	msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
	must(t, err, "original")
	_, err = f.e.store.db.Exec("UPDATE runflow_nodes SET execution_gen=8 WHERE id=?", n.ID)
	must(t, err, "retry during prompt")
	err = f.svc.consumeProjectedDialogReceipt(f.ctx, f.main, msg, request, "dialog:"+msg.ID, msg.Body)
	if !errors.Is(err, errProjectProjectionChanged) || f.receipt(request).State != ProjectInboxReceived {
		t.Fatalf("stale prompt consumed %v %+v", err, f.receipt(request))
	}
	f.process(request)
	if f.agent.calls.Load() != 0 {
		t.Fatal("stale turn called model")
	}
}

func TestProjectWakeParkedWithQuestion(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	n := parkProjectAttempt(t, f, id, 7, "blocked")
	_, err := f.e.store.db.Exec("UPDATE runflow_nodes SET pending_reason='awaiting_answer' WHERE id=?", n.ID)
	must(t, err, "awaiting answer")
	f.sweepOK()
	if len(f.messages()) != 0 {
		t.Fatal("duplicated question route")
	}
}

func TestProjectWakeParkedDuplicate(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	n := parkProjectAttempt(t, f, id, 7, "blocked")
	f.sweepOK()
	f.process(f.requestFor(id))
	f.advance(time.Minute)
	f.sweepOK()
	_, err := f.e.store.AppendRunflowEvent(f.ctx, RunflowEvent{RunID: n.RunID, NodeID: n.NodeID, RunflowNodeID: n.ID, Type: WorkflowEventNodeBlocked, CreatedAt: n.FinishedAt, Payload: map[string]any{"execution_gen": n.ExecutionGen}})
	must(t, err, "duplicate")
	for range 3 {
		f.advance(time.Minute)
		f.sweepOK()
	}
	if len(f.wakes(id)) != 1 || len(f.messages()) != 1 || f.agent.calls.Load() != 1 {
		t.Fatal("duplicate receipt produced another turn")
	}
}

func TestProjectWakeTaskProjectionLag(t *testing.T) {
	for _, outcome := range []string{NodeSuccess, NodeFail, NodePending} {
		for _, when := range []string{"processed", "rapid", "inbox"} {
			t.Run(outcome+"/"+when, func(t *testing.T) {
				f, id := lcWakeResumableProject(t)
				n := parkProjectAttempt(t, f, id, 7, "blocked")
				// Simulate the gap after FinishRunflowNode but before task projection.
				store := f.e.store
				_, err := store.db.Exec("UPDATE tasks SET status='running',started_at=? WHERE id=?", formatProjectTime(time.Now().Add(-time.Minute)), id)
				must(t, err, "running header")
				if outcome != NodePending {
					_, err = store.db.Exec("UPDATE runflow_nodes SET status='running' WHERE id=?", n.ID)
					must(t, err, "start")
					typ := WorkflowEventNodeSucceeded
					if outcome == NodeFail {
						typ = WorkflowEventNodeFailed
					}
					must(t, store.FinishRunflowNode(f.ctx, n, outcome, map[string]any{"outcome": outcome}, time.Now(), typ, nil), "late result")
				}
				var steps []map[string]any
				f.agent.set(func(a *lcTaskEventAgent) {
					a.run = func(ctx context.Context, _ RouterAgentRequest) {
						task, err := f.e.store.GetTask(ctx, id)
						if err != nil {
							t.Error(err)
							return
						}
						progress := projectTaskExecutionSummaries(ctx, f.e.store, []Task{task}, f.svc.ApprovalUser())[id]
						steps = append(steps, projectTaskSummary(ctx, f.svc, f.e.store, task, progress, map[string]any{}))
					}
				})
				f.sweepOK()
				if len(f.messages()) != 0 {
					t.Fatal("premature alert during projection grace")
				}
				var req string
				wantCalls, wantMessages := 1, 1
				if when != "rapid" {
					f.restart()
					f.advance(2 * time.Minute)
					f.sweepOK()
					req = f.requestFor(id)
					if req == "" {
						t.Fatal("missing alert after grace")
					}
					wantMessages++
					if when == "processed" {
						f.process(req)
						if len(steps) != 1 || steps[0]["blocked_reason"] != "task_projection_pending" {
							t.Fatalf("did not retain projection gate: %+v", steps)
						}
						wantCalls++
						f.advance(time.Minute)
						f.sweepOK()
						f.sweepOK()
						if len(f.messages()) != 1 {
							t.Fatal("duplicate lag alert")
						}
					}
				}
				must(t, f.e.store.UpdateTaskStatus(f.ctx, id, StatusPending, false), "project same result")
				if when == "inbox" {
					f.process(req)
					if len(steps) != 0 {
						t.Fatal("superseded lag alert reached model")
					}
				}
				f.restart()
				f.advance(time.Minute)
				f.sweepOK()
				f.sweepOK()
				next := f.requestFor(id)
				if next == "" || next == req || len(f.messages()) != wantMessages {
					t.Fatalf("missing actionable pending wake after %s: messages=%d want=%d", when, len(f.messages()), wantMessages)
				}
				f.process(next)
				f.advance(time.Minute)
				f.sweepOK()
				f.restart()
				f.sweepOK()
				f.sweepOK()
				if len(steps) != wantCalls || len(f.messages()) != wantMessages || len(f.wakes(id)) != wantMessages {
					t.Fatalf("unexpected delivery: steps=%d messages=%d wakes=%d", len(steps), len(f.messages()), len(f.wakes(id)))
				}
				got := steps[len(steps)-1]
				if got["state"] != "ok" || got["blocked_reason"] != nil || got["next_action"] == "wait" || got["next_action"] == nil {
					t.Fatalf("pending fact did not permit inspection: %+v", got)
				}
				t.Logf("gen7 %s: messages=%d turns=%d next=%s", when, wantMessages, wantCalls, got["next_action"])
			})
		}
	}
}

func TestProjectWakeStopScope(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	n := parkProjectAttempt(t, f, id, 7, "blocked")
	now := time.Now().UTC()
	must(t, writeStopScope(f.ctx, f.e.store.db, StopScope{ScopeID: "stopped", RootID: f.root, TaskID: id, RunID: n.RunID, Kind: string(StopScopeStopRun), State: StopScopeStateSealed, Actor: "operator", ResultJSON: "{}", CreatedAt: now, UpdatedAt: now}), "stop")
	f.sweepOK()
	if len(f.messages()) != 0 {
		t.Fatal("stopped Run woke owner")
	}
}
