package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestProjectRepairSameIssueDifferentInstructionDoesNotRequeue(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-cycle-task", "repair-cycle-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "first delivery"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "补齐报告的缺页")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "report unchanged"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	_, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "报告仍不完整，请重新补充")
	if err == nil {
		t.Fatal("same issue without new evidence scheduled a second execution")
	}
	current, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.ExecutionGen != row.ExecutionGen {
		t.Fatalf("generation advanced from %d to %d", row.ExecutionGen, current.ExecutionGen)
	}
}

func TestProjectRepairFactNewEvidenceAndReplay(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-evidence-task", "repair-evidence-run", agentGraph("worker", "reviewer"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	finish := func(r RunflowNode) {
		t.Helper()
		if err := store.BeginRunflowNode(ctx, r, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRunflowNode(ctx, r, RunflowNodeSuccess, map[string]any{"summary": "delivery"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "delivery"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "fix")
	if err != nil {
		t.Fatal(err)
	}
	finish(row)
	reviewer := startWorkflowAgentNode(t, store, run.ID, "reviewer", "review-session")
	example := map[string]any{"counterexample": map[string]any{"command": "go test ./...", "input": "case X", "actual": "exit 1"}}
	if err := store.FinishRunflowNode(ctx, reviewer, RunflowNodeFail, example, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := store.db.QueryRowContext(ctx, `SELECT max(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeFailed, reviewer.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	event := RunflowEvent{Seq: seq}
	source := projectRepairSource{Kind: "failure", ID: run.ID, Seq: event.Seq}
	withSource := context.WithValue(ctx, projectRepairSourceKey{}, source)
	row, err = svc.requestProjectRepair(withSource, root.ID, run.TaskID, run.ID, row.ID, "fix new counterexample")
	if err != nil {
		t.Fatal(err)
	}
	finish(row)
	// A freshly numbered event with the same content cannot buy another dispatch.
	event, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "reviewer", RunflowNodeID: reviewer.ID, Type: WorkflowEventNodeFailed, Payload: map[string]any{"execution_gen": reviewer.ExecutionGen}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	source.Seq = event.Seq
	_, err = svc.requestProjectRepair(context.WithValue(ctx, projectRepairSourceKey{}, source), root.ID, run.TaskID, run.ID, row.ID, "another wording")
	if !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("repeat: %v", err)
	}
}

func TestProjectRepairFactSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-restart-task", "repair-restart-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "fix")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc.stores = map[string]*TaskStore{root.ID: reopened}
	_, err = svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "different wording")
	if !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("after restart: %v", err)
	}
}

func TestProjectRepairConcurrentOneDispatch(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-race-task", "repair-race-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, instruction := range []string{"fix A", "different wording"} {
		go func(instruction string) {
			<-start
			_, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, instruction)
			results <- err
		}(instruction)
	}
	close(start)
	successes := 0
	for range 2 {
		if <-results == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful dispatches=%d", successes)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM runflow_events WHERE run_id=? AND type=? AND json_extract(payload_json,'$.project_repair_fact') IS NOT NULL`, run.ID, projectCorrectionFactEvent).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("fact receipts=%d", count)
	}
}

func TestProjectRepairDependencyContinuationUsesChangedResult(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("worker", "dependency")
	graph.Edges = []WorkflowEdge{{From: "dependency", To: "worker"}}
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-dependency-task", "repair-dependency-run", graph)
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "initial correction")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "dependency"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	dependency := startWorkflowAgentNode(t, store, run.ID, "dependency", "dependency-session")
	if err = store.FinishRunflowNode(ctx, dependency, RunflowNodeSuccess, map[string]any{"decision": "approved"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err = store.db.QueryRowContext(ctx, `SELECT max(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeSucceeded, dependency.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	source := projectRepairSource{Kind: "dependency", ID: run.ID, Seq: seq}
	next, err := svc.requestProjectRepair(context.WithValue(ctx, projectRepairSourceKey{}, source), root.ID, run.TaskID, run.ID, row.ID, "dependency resolved")
	if err != nil || next.ExecutionGen != row.ExecutionGen+1 {
		t.Fatalf("continue: %+v %v", next, err)
	}
}

func TestProjectRepairAcceptsNewOriginalUserMessage(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-user-task", "repair-user-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "initial correction")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	brief, err := json.Marshal(map[string]any{"trigger": map[string]any{"user_message": map[string]any{"id": "new-user-message", "body": "Please also handle input X", "at": at}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO router_decisions(id,task_id,root_id,trigger_kind,turn_id,brief_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, "decision-new-user", run.TaskID, root.ID, string(RouterTriggerUserMessage), "turn-new-user", string(brief), "done", at, at)
	if err != nil {
		t.Fatal(err)
	}
	source := projectRepairSource{Kind: "user_message", ID: "new-user-message"}
	next, err := svc.requestProjectRepair(context.WithValue(ctx, projectRepairSourceKey{}, source), root.ID, run.TaskID, run.ID, row.ID, "handle X")
	if err != nil || next.ExecutionGen != row.ExecutionGen+1 {
		t.Fatalf("new user requirement: %+v %v", next, err)
	}
}

func TestProjectRepairFactCannotBeBypassedBySend(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-send-task", "repair-send-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "correct report")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	row, err = store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, projectCorrectionFactKey{}, true)
	_, err = store.deliverMessageToNodeSession(ctx, run.TaskID, "route-send:pact-new:2", "reword same correction", "router", row.ID, "", &row)
	if !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("send bypass: %v", err)
	}
	var count int
	if err = store.db.QueryRowContext(ctx, `SELECT count(*) FROM message_queue WHERE id=?`, "route-send:pact-new:2").Scan(&count); err != nil || count != 0 {
		t.Fatalf("queued=%d err=%v", count, err)
	}
}

func TestProjectRepairFactCannotBeBypassedByResume(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-resume-task", "repair-resume-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "correct report")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodeFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	row, err = store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, projectCorrectionFactKey{}, true)
	_, changed, err := store.createRetryRunflowNodeWithSessionMode(ctx, run, row, RouterSessionModeContinue, "bound")
	if changed || !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("resume bypass: changed=%v err=%v", changed, err)
	}
}
