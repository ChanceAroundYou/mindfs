package kanban

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func parkProjectAttempt(t *testing.T, f *lcWakeRouteFixture, task string, gen int64, outcome string) RunflowNode {
	t.Helper()
	ctx, store := f.ctx, f.e.store
	run := &Runflow{ID: "run-" + task, TaskID: task, Revision: 1, Graph: wfDef(wfNode("p8", NodeKindAgent))}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "workflow")
	n := RunflowNode{ID: run.ID + ":p8::0", RunID: run.ID, NodeID: "p8", SessionKey: "private-worker", ExecutionGen: gen, Status: RunflowNodePending}
	_, _, err := store.ClaimRunflowNode(ctx, n)
	must(t, err, "claim")
	must(t, store.BeginRunflowNode(ctx, n, time.Now()), "start")
	n, err = store.RunflowNodeByID(ctx, n.ID)
	must(t, err, "running")
	kind := WorkflowEventNodeBlocked
	if outcome == "silent" {
		kind = WorkflowEventNodeSilent
	}
	n, err = f.svc.persistWorkflowNodeTerminal(ctx, store, n, RunflowNodePending, kind, map[string]any{"outcome": outcome, "reason": "private-worker-output"}, "blocked")
	must(t, err, "settle")
	return n
}

func TestProjectWakeParkedRestart(t *testing.T) {
	for _, outcome := range []string{"blocked", "silent"} {
		t.Run(outcome, func(t *testing.T) {
			f, id := lcWakeResumableProject(t)
			f.sweepOK()
			n := parkProjectAttempt(t, f, id, 7, outcome)
			f.restart() // no delivery signal survived
			f.advance(time.Minute)
			f.sweepOK()
			request := f.requestFor(id)
			msgs := f.messages()
			if len(msgs) != 1 || request == "" || !strings.Contains(msgs[0].Body, "reason=node_parked") || !strings.Contains(msgs[0].Body, "execution_gen=7") || strings.Contains(msgs[0].Body, "private-worker") {
				t.Fatalf("missing safe parked wake: %+v", msgs)
			}
			f.process(request)
			f.advance(time.Minute)
			f.sweepOK()
			f.restart()
			for range 3 {
				f.advance(time.Minute)
				f.sweepOK()
			}
			if len(f.messages()) != 1 || f.agent.calls.Load() != 1 || len(f.wakes(id)) != 1 {
				t.Fatal("unchanged fact caused another dispatch")
			}
			store := f.e.store
			run, err := store.RunflowByID(f.ctx, n.RunID)
			must(t, err, "run")
			next, ok, err := store.requeueNode(f.ctx, run, n, n, "")
			if err != nil || !ok {
				t.Fatalf("requeue %t %v", ok, err)
			}
			must(t, store.BeginRunflowNode(f.ctx, next, time.Now()), "begin")
			next, err = store.RunflowNodeByID(f.ctx, n.ID)
			must(t, err, "next")
			_, err = f.svc.persistWorkflowNodeTerminal(f.ctx, store, next, RunflowNodePending, WorkflowEventNodeBlocked, n.Output, "again")
			must(t, err, "settle again")
			f.sweepOK()
			if len(f.messages()) != 2 || !strings.Contains(f.messages()[1].Body, "execution_gen=8") {
				t.Fatalf("new generation missing: %+v", f.messages())
			}
		})
	}
}

func TestProjectWakeParkedStaleAtConsumption(t *testing.T) {
	for name, query := range map[string]string{
		"retry":                  "UPDATE runflow_nodes SET execution_gen=8",
		"same-generation-change": "UPDATE runflow_nodes SET status='success'",
		"wrong-run":              "UPDATE task_execution_engines SET runflow_id='other'",
		"pause":                  "INSERT INTO task_events(id,task_id,type,created_at) SELECT 'pause',id,'task_paused','2026' FROM tasks WHERE id=?",
		"archived":               "UPDATE tasks SET archived_at='2026'",
	} {
		t.Run(name, func(t *testing.T) {
			f, id := lcWakeResumableProject(t)
			parkProjectAttempt(t, f, id, 7, "blocked")
			f.sweepOK()
			request := f.requestFor(id)
			if request == "" {
				t.Fatal("no parked wake")
			}
			var args []any
			if strings.Contains(query, "?") {
				args = append(args, id)
			}
			_, err := f.e.store.db.Exec(query, args...)
			must(t, err, "drift")
			f.process(request)
			if f.agent.calls.Load() != 0 {
				t.Fatal("stale input reached model")
			}
		})
	}
}

func TestProjectWakeParkedConcurrent(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	f.sweepOK()
	parkProjectAttempt(t, f, id, 7, "blocked")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { _ = f.sweep() })
	}
	wg.Wait()
	f.advance(time.Minute)
	f.sweepOK()
	if len(f.messages()) != 1 || len(f.wakes(id)) != 1 {
		t.Fatalf("concurrent wakes: %v %v", f.messages(), f.wakes(id))
	}
}

func TestProjectWakeLateTurnToAction(t *testing.T) {
	testLateTurnToAction(t, nil)
}

func testLateTurnToAction(t *testing.T, decide func(context.Context, string) (string, error)) {
	ctx := t.Context()
	f := forceCloseFixture(t, "task-a")
	id := f.tasks["task-a"]
	f.svc.SetApprovalCreator(nil)
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, id): {done: make(chan struct{})}}
	defer func() { f.svc.workflowDrives = nil }()
	_, err := f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=6,session_key='worker' WHERE id='node-closeout'")
	must(t, err, "gen6")
	var calls int
	var settled string
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		calls++
		tools := map[string]RouterToolSpec{}
		for _, spec := range req.Tools {
			tools[spec.Name] = spec
		}
		action := func(name string, args map[string]any) error {
			spec, ok := tools[name]
			if !ok {
				return fmt.Errorf("missing %s", name)
			}
			got, err := lcInvokeActionTool(ctx, spec, args)
			if err != nil || !got.Processed {
				return fmt.Errorf("%s %+v %v", name, got, err)
			}
			return nil
		}
		read := func() (string, error) {
			spec, ok := tools["project_tasks"]
			if !ok {
				return "", fmt.Errorf("no tasks")
			}
			return spec.Handler(ctx, []byte(`{"task":"`+id+`"}`))
		}
		want := []string{"repair", "wait", "schedule"}
		if calls > len(want) {
			return fmt.Errorf("unexpected turn %d", calls)
		}
		choice := want[calls-1]
		if decide != nil {
			raw, err := read()
			if err != nil {
				return err
			}
			choice, err = decide(ctx, raw)
			if err != nil {
				return err
			}
			if choice != want[calls-1] {
				return fmt.Errorf("unexpected action on turn %d: %s", calls, choice)
			}
		}
		switch choice {
		case "repair":
			return action("project_request_repair", map[string]any{"task_id": id, "run_id": f.runID, "node_run_id": "node-closeout", "instruction": "核对原交付，等待外部结果时明确缺项"})
		case "wait":
			raw, err := read()
			if err != nil || !strings.Contains(raw, `"source":"task_change"`) {
				return fmt.Errorf("no verified waiting source: %s %v", raw, err)
			}
			return nil
		case "schedule":
			raw, err := read()
			if err != nil || !strings.Contains(raw, "new_fact_required") || !strings.Contains(raw, `"execution_gen":7`) {
				return fmt.Errorf("no precise blocker: %s %v", raw, err)
			}
			if err := action("project_schedule_check", map[string]any{"task_id": id, "at": time.Now().Add(time.Hour).Format(time.RFC3339), "reason": "核对原定外部交付窗口，仅复查一次"}); err != nil {
				return err
			}
			settled, err = read()
			return err
		}
		return fmt.Errorf("unexpected turn %d", calls)
	}
	msg := f.postMessage(t, "one", "第 6 代交付已经返回，请立即在原节点接续一次核实，外部结果一小时后可查。已接续就不再派发。")
	if decide == nil {
		f.serveProjectDialog(t, msg)
	} else {
		// Direct dispatch lets the opt-in model use its own timeout.
		must(t, f.rs.dispatchProjectDialog(ctx, f.store, f.binds["main"], msg), "initial dispatch")
	}
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "row")
	if row.ExecutionGen != 7 {
		t.Fatal("no real retry")
	}
	_, err = f.store.db.Exec("INSERT INTO runflow_events(run_id,seq,type,created_at) VALUES (?,33,'run_resumed','2026-12-30T17:29:50Z')", row.RunID)
	must(t, err, "older history")
	must(t, f.store.BeginRunflowNode(ctx, row, time.Now()), "gen7 starts")
	row, err = f.store.RunflowNodeByID(ctx, row.ID)
	must(t, err, "running")
	main := f.binds["main"]
	now := time.Now()
	sweep := func() {
		now = now.Add(time.Minute)
		must(t, f.svc.sweepTaskWake(ctx, f.store, f.svc.ApprovalUser(), now, nil), "sweep")
	}
	sweep()
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	must(t, err, "route")
	ev, _, err := NewRouterStore(f.store.db).InsertEvent(ctx, RouterEvent{RootID: f.rootID, TaskID: id, RunID: f.runID, Kind: RouterEventTurnSettled, InstanceKey: "settled-7", TurnID: "worker-turn", PayloadJSON: `{"node_run_id":"node-closeout","failed":false}`})
	must(t, err, "turn event")
	applied, err := f.rs.forwardCoordinateProjectEvent(ctx, f.store, state, main, ev)
	if err != nil || applied {
		t.Fatalf("early turn: %t %v", applied, err)
	}
	dispatch := func() {
		msg, err := nextProjectDialogMessage(ctx, f.store, main)
		must(t, err, "next event")
		must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "dispatch")
	}
	dispatch()
	applied, err = f.rs.forwardCoordinateProjectEvent(ctx, f.store, state, main, ev)
	if err != nil || !applied {
		t.Fatalf("no early processed receipt %t %v", applied, err)
	}
	run, err := f.store.RunflowByID(ctx, row.RunID)
	must(t, err, "run")
	_, err = f.svc.finalizeWorkflowNodeResult(ctx, f.store, run, run.Graph.Nodes[0], row, WorkflowNodeResult{Outcome: WorkflowNodeBlocked, Reason: "等待外部交付"})
	must(t, err, "late node result")
	var seq int
	must(t, f.store.db.QueryRow("SELECT seq FROM runflow_events WHERE type='node_blocked' AND run_id=?", row.RunID).Scan(&seq), "late seq")
	if seq != 35 {
		t.Fatalf("late seq %d", seq)
	}
	sweep()
	dispatch()
	for range 4 {
		sweep()
	}
	var users, checks, wakes int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM project_dialog_messages WHERE origin=?", ProjectDialogOriginUser).Scan(&users), "user count")
	must(t, f.store.db.QueryRow("SELECT count(*) FROM router_events WHERE kind='scheduled_check'").Scan(&checks), "checks")
	must(t, f.store.db.QueryRow("SELECT count(*) FROM project_wait_wakeups WHERE source_id=?", id).Scan(&wakes), "wakes")
	if users != 1 || calls != 3 || checks != 1 || wakes != 1 || !strings.Contains(settled, `"source":"scheduled_check"`) {
		t.Fatalf("users=%d calls=%d checks=%d wakes=%d summary=%s", users, calls, checks, wakes, settled)
	}
	t.Logf("users=%d, gen7 turn_settled processed → seq%d node_blocked → wakes=%d, scheduled_check=%d, turns=%d", users, seq, wakes, checks, calls)
}
