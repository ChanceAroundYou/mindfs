package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	if !errors.Is(err, errProjectRepairNoNewFact) || !strings.Contains(err.Error(), run.ID) {
		t.Fatalf("same issue must return previous receipt and next step: %v", err)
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

func TestProjectRepairCounterexampleFromTargetSnapshot(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-self-task", "repair-self-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	row, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "first correction")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	output := map[string]any{"counterexample": map[string]any{"command": "go test ./x", "input": "case x", "actual": "exit 1"}}
	if err = store.FinishRunflowNode(ctx, row, RunflowNodeFail, output, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err = store.db.QueryRowContext(ctx, `SELECT max(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeFailed, row.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	source := projectRepairSource{Kind: "failure", ID: run.ID, Seq: seq}
	next, err := svc.requestProjectRepair(context.WithValue(ctx, projectRepairSourceKey{}, source), root.ID, run.TaskID, run.ID, row.ID, "fix counterexample")
	if err != nil || next.ExecutionGen != row.ExecutionGen+1 {
		t.Fatalf("same node: %+v %v", next, err)
	}
}

func TestProjectRepairCompletionBudgetIsAdditionalCap(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("worker")
	graph.Completion = &CompletionContract{MaxRepairs: 1}
	store, _, run, _ := newWorkflowCommentFixture(t, "repair-budget-task", "repair-budget-run", graph)
	_, err := store.db.ExecContext(ctx, `INSERT INTO task_completion(task_id,run_id,status,repairs_used,updated_at) VALUES(?,?,?,?,?)`, run.TaskID, run.ID, CompletionStatusBlocked, 1, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	check := func() error {
		tx, e := store.db.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		return guardProjectRepairBudgetTx(ctx, tx, run)
	}
	// The existing completion rejection already reserved the first round; do not double charge it.
	if err = check(); err != nil {
		t.Fatalf("first allowed repair: %v", err)
	}
	_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "worker", RunflowNodeID: "node", Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "legacy", "category": "defect", "execution_gen": 1}, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "worker", RunflowNodeID: "node", Type: WorkflowEventNodeRetried, Payload: map[string]any{"reason": "project_repair", "execution_gen": 1}, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err = check(); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("budget exhausted: %v", err)
	}
}

func TestProjectRepairDefaultBudgetDoesNotCapNewVerifiedFacts(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "repair-default-budget-task", "repair-default-budget-run", agentGraph("worker"))
	_, err := store.db.ExecContext(ctx, `INSERT INTO task_completion(task_id,run_id,status,repairs_used,updated_at) VALUES(?,?,?,?,?)`, run.TaskID, run.ID, CompletionStatusBlocked, 99, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < defaultCompletionMaxRepairs+1; i++ {
		if _, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "worker", RunflowNodeID: fmt.Sprintf("node-%d", i), Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": fmt.Sprintf("failure:%d", i), "category": "defect"}, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = guardProjectRepairBudgetTx(ctx, tx, run); err != nil {
		t.Fatalf("default budget must allow a distinct verified fact: %v", err)
	}
}

func TestProjectRepairExplicitBudgetStartsFreshOnNewRun(t *testing.T) {
	ctx := context.Background()
	graph := agentGraph("worker")
	graph.Completion = &CompletionContract{MaxRepairs: 1}
	store, _, run, _ := newWorkflowCommentFixture(t, "repair-new-run-budget-task", "repair-new-run-budget-old", graph)
	_, err := store.db.ExecContext(ctx, `INSERT INTO task_completion(task_id,run_id,status,repairs_used,updated_at) VALUES(?,?,?,?,?)`, run.TaskID, run.ID, CompletionStatusBlocked, 99, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "worker", RunflowNodeID: "old-node", Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "old-fact", "category": "defect"}, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	next := *run
	next.ID = "repair-new-run-budget-new"
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = guardProjectRepairBudgetTx(ctx, tx, &next); err != nil {
		t.Fatalf("old run budget must not cap a new run: %v", err)
	}
}

func TestProjectRepairDependencyRejectsStaleAndOldRun(t *testing.T) {
	for _, oldRun := range []bool{false, true} {
		t.Run(fmt.Sprint("old_run=", oldRun), func(t *testing.T) {
			ctx := context.Background()
			graph := agentGraph("worker", "dependency")
			graph.Edges = []WorkflowEdge{{From: "dependency", To: "worker"}}
			store, _, run, _ := newWorkflowCommentFixture(t, "repair-stale-task", "repair-stale-old", graph)
			dep := startWorkflowAgentNode(t, store, run.ID, "dependency", "dep")
			if err := store.FinishRunflowNode(ctx, dep, RunflowNodeSuccess, map[string]any{"decision": "approved"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
				t.Fatal(err)
			}
			var seq int64
			if err := store.db.QueryRowContext(ctx, `SELECT max(seq) FROM runflow_events WHERE run_id=? AND type=? AND node_run_id=?`, run.ID, WorkflowEventNodeSucceeded, dep.ID).Scan(&seq); err != nil {
				t.Fatal(err)
			}
			source := projectRepairSource{Kind: "dependency", ID: run.ID, Seq: seq}
			if oldRun {
				run.NodeStates = map[string]string{"worker": RunflowNodeSuccess, "dependency": RunflowNodeSuccess}
				if err := store.SaveRunflow(ctx, run); err != nil {
					t.Fatal(err)
				}
				run = &Runflow{ID: "repair-stale-new", TaskID: run.TaskID, Revision: 1, Graph: graph}
				if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
					t.Fatal(err)
				}
			}
			row := startWorkflowAgentNode(t, store, run.ID, "worker", "worker")
			if err := store.FinishRunflowNode(ctx, row, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "dependency"}, time.Now(), WorkflowEventNodeBlocked, nil); err != nil {
				t.Fatal(err)
			}
			row, err := store.RunflowNodeByID(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = preflightProjectRepairFact(ctx, store, run, row, &source); !errors.Is(err, ErrProjectActionSubmitInvalid) {
				t.Fatalf("stale dependency: %v", err)
			}
		})
	}
}

func TestProjectRepairAcceptsNewUserFactWithinSameSecond(t *testing.T) {
	ctx := context.Background()
	store, _, run, root := newWorkflowCommentFixture(t, "repair-same-second-task", "repair-same-second-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	row, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	second := time.Now().UTC().Truncate(time.Second)
	dispatched := second.Add(100 * time.Millisecond)
	messageAt := second.Add(200 * time.Millisecond).Format(time.RFC3339Nano)
	_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "legacy", "category": "defect"}, CreatedAt: dispatched})
	if err != nil {
		t.Fatal(err)
	}
	brief, err := json.Marshal(map[string]any{"trigger": map[string]any{"user_message": map[string]any{"id": "same-second", "body": "new requirement", "at": messageAt}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO router_decisions(id,task_id,root_id,trigger_kind,turn_id,brief_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, "same-second-decision", run.TaskID, root.ID, string(RouterTriggerUserMessage), "same-second-turn", string(brief), "done", messageAt, messageAt)
	if err != nil {
		t.Fatal(err)
	}
	source := projectRepairSource{Kind: "user_message", ID: "same-second"}
	if err = preflightProjectRepairFact(ctx, store, run, row, &source); err != nil {
		t.Fatalf("later same-second message: %v", err)
	}
}
