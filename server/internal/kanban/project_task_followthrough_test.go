package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func readFollowthrough(t *testing.T, f *lcCloseoutFixture) map[string]any {
	t.Helper()
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	must(t, err, "task")
	progress := projectTaskExecutionSummaries(ctx, f.store, []Task{task}, f.svc.ApprovalUser())[task.ID]
	return projectTaskSummary(ctx, f.svc, f.store, task, progress, map[string]any{})
}

func TestProjectOwnerBlockLatestNode(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	ctx := t.Context()
	f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "block"), true))
	run, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "run")
	run.Graph.Nodes = append(run.Graph.Nodes, wfNode("evidence", NodeKindAgent))
	run.Graph.Edges = []WorkflowEdge{{From: "evidence", To: "build"}}
	must(t, f.store.SaveRunflow(ctx, run), "dependency")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=7,status='running',session_key='worker' WHERE id='node-closeout'")
	must(t, err, "gen7")
	n, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "gen7")
	n, err = f.svc.persistWorkflowNodeTerminal(ctx, f.store, n, RunflowNodePending, WorkflowEventNodeBlocked, map[string]any{"outcome": "blocked", "reason": "missing dependency"}, "missing dependency")
	must(t, err, "block")
	first := readFollowthrough(t, f)
	raw, _ := json.Marshal(first)
	if first["next_action"] != "inspect_nodes" || first["continuations"] != nil || !strings.Contains(string(raw), "owner_block") || !strings.Contains(string(raw), `"execution_gen":7`) || !strings.Contains(string(raw), "review_or_owner_gate") {
		t.Fatalf("old owner block hid current node: %s", raw)
	}
	dep := RunflowNode{RunID: f.runID, ID: "node-upstream", NodeID: "evidence", Status: RunflowNodeRunning, ExecutionGen: 3}
	must(t, f.store.UpsertRunflowNode(ctx, dep), "dependency")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=? WHERE id=?", dep.ExecutionGen, dep.ID)
	must(t, err, "dependency generation")
	before, err := projectRunWakeFact(ctx, f.store.db, f.rootID, run.TaskID, run.ID, 2)
	must(t, err, "blocked wake")
	dep, err = f.svc.persistWorkflowNodeTerminal(ctx, f.store, dep, RunflowNodeSuccess, WorkflowEventNodeSucceeded, map[string]any{"artifact": "ref-1"}, "ok")
	must(t, err, "resolved")
	after, err := projectRunWakeFact(ctx, f.store.db, f.rootID, run.TaskID, run.ID, 2)
	must(t, err, "dependency wake")
	if before.version == after.version || after.reason != "node_parked" {
		t.Fatalf("dependency not observed %+v -> %+v", before, after)
	}
	var seq int64
	must(t, f.store.db.QueryRow("SELECT seq FROM runflow_events WHERE type='node_succeeded' AND node_run_id=?", dep.ID).Scan(&seq), "dependency receipt")
	s := readFollowthrough(t, f)
	raw, _ = json.Marshal(s)
	if s["next_action"] != "project_request_repair" || !strings.Contains(string(raw), `"kind":"dependency"`) || !strings.Contains(string(raw), "owner_block") {
		t.Fatalf("missing evidence path: %s", raw)
	}
	src := projectRepairSource{Kind: "dependency", ID: run.ID, Seq: seq}
	must(t, preflightProjectRepairFact(ctx, f.store, run, n, &src), "verified dependency")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?", dep.ID)
	must(t, err, "drift")
	if r := readFollowthrough(t, f); r["continuations"] != nil || r["next_action"] == "project_request_repair" {
		t.Fatalf("stale source: %+v", r)
	}
	guard := context.WithValue(ctx, projectRepairSourceKey{}, src)
	_, err = f.svc.requestProjectRepair(guard, f.rootID, run.TaskID, run.ID, n.ID, "use stale evidence")
	if err == nil {
		t.Fatal("source changed under writer")
	}
}

func TestProjectFollowthroughPaused(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	ctx := t.Context()
	n, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "row")
	n.Status, n.FinishedAt, n.SessionKey = RunflowNodePending, time.Now().UTC(), "worker"
	n.Output = map[string]any{"outcome": "blocked", "reason": "waiting"}
	must(t, f.store.UpsertRunflowNode(ctx, n), "blocked")
	id := f.tasks["task-a"]
	must(t, f.store.AddEvent(ctx, TaskEvent{ID: "paused", TaskID: id, Type: "task_paused", Payload: "{}", CreatedAt: time.Now().UTC()}), "pause")
	s := readFollowthrough(t, f)
	if s["continuations"] != nil || s["next_action"] == "project_request_repair" || s["blocked_reason"] != "task_paused" {
		t.Fatalf("pause hidden %+v", s)
	}
	if _, err := f.svc.preflightProjectRepair(ctx, f.rootID, id, f.runID, n.ID, "retry"); err == nil {
		t.Fatal("paused retry available")
	}
}

func TestProjectFollowthroughApprovalReceipt(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	id := f.tasks["task-a"]
	a := f.request(t, "record_acceptance", lcEvidence("result.txt"), true)
	before := readFollowthrough(t, f)
	if before["blocked_reason"] != "pending" || before["next_action"] != "inspect_action" {
		t.Fatalf("pending not shown: %+v", before)
	}
	fact := func() projectRunFact {
		v, err := projectRunWakeFact(ctx, f.store.db, f.rootID, id, f.runID, 2)
		must(t, err, "fact")
		return v
	}
	initial := fact()
	if initial.reason != "review" {
		t.Fatalf("missing initial review: %+v", initial)
	}
	f.approve(t, a)
	next := fact()
	if next.version == initial.version || next.reason != "review" || next.version != fact().version {
		t.Fatalf("approval not observed: %+v → %+v", initial, next)
	}
	summary := readFollowthrough(t, f)
	_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "complete_task", projectCloseoutArgs{TaskID: id, RunID: f.runID})
	must(t, err, "completion preflight after approval")
	if summary["next_action"] != "project_complete_task" || summary["pending_action"] != nil {
		t.Fatalf("no next step %+v", summary)
	}
	_, err = f.store.db.Exec("UPDATE pending_asks SET action_precondition_json=json_set(action_precondition_json,'$.snapshot_hash','other') WHERE id=?", a.ID)
	must(t, err, "wrong snapshot")
	if got := fact(); got.version != initial.version {
		t.Fatal("untrusted receipt advanced cursor")
	}
}

func TestProjectFollowthroughWaitProof(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	ctx := t.Context()
	id := f.tasks["task-a"]
	_, err := f.store.db.Exec("UPDATE runflow_nodes SET status='running' WHERE id='node-closeout'")
	must(t, err, "running")
	if s := readFollowthrough(t, f); s["next_action"] == "wait" || s["blocked_reason"] != "wake_unverified" {
		t.Fatalf("guessed wait %+v", s)
	}
	must(t, f.svc.recoverSingleProjectTaskWake(ctx, f.store, f.svc.ApprovalUser(), time.Now(), id), "recover")
	if s := readFollowthrough(t, f); s["next_action"] != "wait" || s["wait_sources"] == nil {
		t.Fatalf("no verified wait %+v", s)
	}
	_, err = f.store.db.Exec("UPDATE project_waits SET paused=1 WHERE status='waiting'")
	must(t, err, "pause subscription")
	if s := readFollowthrough(t, f); s["next_action"] == "wait" || s["wait_sources"] != nil {
		t.Fatalf("paused wait %+v", s)
	}
}

// Task-312：wake 收据视图必须暴露唤醒携带的 ask_id，负责人才能把唤醒收据与
// 原问题精确关联（#310 形状的诊断此前只能靠翻原始 payload）。
func TestProjectObservationWakeViewExposesAskID(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_wake_ask", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	ctx := t.Context()
	const id = "task_wake_ask_312"
	if _, err := f.store.CreateTask(ctx, Task{ID: id, TaskNumber: 312, RootID: f.rootID, Status: StatusPending}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PendingAskStoreForRoot(f.rootID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.PostProjectTaskEvent(ctx, f.mainBinding(t), lcTaskEventBatch(f.rootID, "wake-312",
		TaskWakeEvent{TaskID: id, Reason: "awaiting_user", AskID: "ask_312_first", Number: 312})); err != nil {
		t.Fatal(err)
	}
	var got string
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			raw, err := tool.Handler(ctx, []byte(`{"view":"wake","task":"312"}`))
			if err != nil {
				t.Fatalf("wake inspect: %v", err)
			}
			got = raw
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
		}
		t.Fatal("project_inspect not bound")
		return RouterAgentResult{}, nil
	}
	msg := f.postMessage(t, "wake312", "check")
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "wake-312") || !strings.Contains(got, "ask_312_first") {
		t.Fatalf("wake view missing ask binding: %s", got)
	}
}

func seedProjectProgressBatch(t *testing.T, f *lcDialogActionFixture) {
	t.Helper()
	ctx := t.Context()
	for i := 0; i < 8; i++ {
		cardID := fmt.Sprintf("task_batch_%02d", i)
		if _, err := f.store.CreateTask(ctx, Task{ID: cardID, TaskNumber: 300 + i, RootID: f.rootID, Status: StatusPending, Name: "batch"}, TaskEvent{ID: "event-" + cardID, TaskID: cardID, Type: "created", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if i < 4 {
			run := &Runflow{ID: fmt.Sprintf("run_batch_%02d", i), TaskID: cardID, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
			if err := f.store.CreateRunflowAndSetEngine(ctx, run); err != nil {
				t.Fatal(err)
			}
			statuses := []RunflowNode{{ID: fmt.Sprintf("node_batch_%02d", i), RunID: run.ID, NodeID: "build", Status: RunflowNodeRunning}}
			if i == 1 {
				statuses[0].Status, statuses[0].PendingReason = RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer
			}
			if i == 2 {
				statuses[0].Status = RunflowNodeSuccess
			}
			if i == 3 {
				statuses[0].Status = RunflowNodeFail
				statuses = append(statuses, RunflowNode{ID: "node_batch_03_pending", RunID: run.ID, NodeID: "next", Status: RunflowNodePending})
			}
			for _, node := range statuses {
				if err := f.store.UpsertRunflowNode(ctx, node); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestProjectFollowthroughOwnerWithoutReviewTable(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	run, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "original run")
	must(t, f.store.AddEvent(ctx, TaskEvent{ID: "old-block", TaskID: run.TaskID, Type: "project_effect", Payload: `{"run_id":"` + run.ID + `","owner_outcome":"block"}`, CreatedAt: time.Now().UTC()}), "owner block")
	_, err = f.store.db.Exec("DROP TABLE IF EXISTS project_delivery_reviews")
	must(t, err, "legacy review schema")
	tx, err := f.store.db.Begin()
	must(t, err, "tx")
	defer tx.Rollback()
	if err = guardUnsourcedReviewRepairTx(ctx, tx, run, true); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("missing owner guard %v", err)
	}
}
