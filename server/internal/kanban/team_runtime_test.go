package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Task 10 runtime acceptance: the Leader aggregates Teammate reports by DAG,
// node failures propagate through the existing driver semantics, and continue
// stays a Leader decision (retry) rather than a second coordination state.

func TestTeamLeaderAggregatesNodeReportsInDAGOrder(t *testing.T) {
	run := &Runflow{
		ID:     "run-team-aggregate",
		TaskID: "task-1",
		Graph:  agentGraph("plan", "build", "verify"),
	}
	// Deliberately insert rows out of graph order and with an older failed
	// attempt so the test proves ordering and latest-attempt selection.
	runflowNodes := []RunflowNode{
		{NodeID: "verify", Status: RunflowNodeFail, Attempt: 1, Output: map[string]any{"error": "verify failed"}},
		{NodeID: "build", Status: RunflowNodeFail, Attempt: 1, Output: map[string]any{"error": "build attempt 1 failed"}},
		{NodeID: "plan", Status: RunflowNodeSuccess, Attempt: 1, Output: map[string]any{"summary": "plan ready"}},
		{NodeID: "build", Status: RunflowNodeSuccess, Attempt: 2, Output: map[string]any{"summary": "build ok"}},
	}

	cards, truncated := briefNodeCards(run, runflowNodes)
	if truncated != 0 {
		t.Fatalf("unexpected truncation for %d nodes", len(run.Graph.Nodes))
	}
	gotOrder := make([]string, 0, len(cards))
	for _, card := range cards {
		gotOrder = append(gotOrder, card.NodeID)
	}
	wantOrder := []string{"plan", "build", "verify"}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("card order = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("card order = %v, want %v", gotOrder, wantOrder)
		}
	}

	byID := map[string]RouterBriefNode{}
	for _, card := range cards {
		byID[card.NodeID] = card
	}
	if got := byID["build"]; got.Attempt != 2 || got.Status != RunflowNodeSuccess || got.Summary != "build ok" {
		t.Fatalf("build card = %+v, want latest attempt 2 success with summary", got)
	}
	if got := byID["verify"]; got.Status != RunflowNodeFail || got.Summary != "verify failed" {
		t.Fatalf("verify card = %+v, want failed with failure reason", got)
	}
	if !containsString(byID["verify"].Actions, "resume_node") {
		t.Fatalf("verify actions = %v, want resume_node so the Leader can continue", byID["verify"].Actions)
	}
}

func TestTeamNodeFailurePropagatesAndLeaderRetryContinues(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build", "verify"), "run-team-fail")
	runner := newRuntimeRunner(-1)
	runner.errs = []error{errors.New("build failed")}
	svc.SetWorkflowNodeRunner(runner)

	if err := svc.WakeRunflow(ctx, root.ID, task.ID, "test"); err != nil {
		t.Fatalf("Wake: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)

	if calls := runner.calls(); calls != 1 {
		t.Fatalf("runner calls = %d, want 1: downstream must not run after an upstream failure", calls)
	}
	build, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("build node run: %v", err)
	}
	if build.Status != RunflowNodeFail {
		t.Fatalf("build status = %q, want fail", build.Status)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0, 1); !errors.Is(err, ErrRunflowNodeNotFound) {
		t.Fatalf("verify row err = %v, want no row (failure propagation)", err)
	}

	fresh, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("list node runs: %v", err)
	}
	cards, _ := briefNodeCards(fresh, runflowNodes)
	byID := map[string]RouterBriefNode{}
	for _, card := range cards {
		byID[card.NodeID] = card
	}
	if got := byID["build"]; got.Status != RunflowNodeFail || got.Summary != "build failed" {
		t.Fatalf("build card = %+v, want failed with propagated reason", got)
	}
	if !containsString(byID["build"].Actions, "resume_node") {
		t.Fatalf("build actions = %v, want resume_node", byID["build"].Actions)
	}
	if got := byID["verify"]; got.Status != RunflowNodePending {
		t.Fatalf("verify card = %+v, want pending and undispatched", got)
	}

	// The Leader continues the failed node; the existing retry path links a new
	// attempt and the driver then advances to the downstream Teammate.
	if _, err := svc.CreateWorkflowNodeAttempt(ctx, root.ID, task.ID, build.ID, "user_retry"); err != nil {
		t.Fatalf("CreateWorkflowNodeAttempt: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)

	retried, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("retry build row: %v", err)
	}
	if retried.Status != RunflowNodeSuccess || retried.ID != build.ID || retried.ExecutionGen != build.ExecutionGen+1 {
		t.Fatalf("retry build = %+v, want success linked to %s", retried, build.ID)
	}
	verify, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0, 1)
	if err != nil {
		t.Fatalf("verify row after continue: %v", err)
	}
	if verify.Status != RunflowNodeSuccess {
		t.Fatalf("verify status = %q, want success after Leader continue", verify.Status)
	}
	if calls := runner.calls(); calls != 3 {
		t.Fatalf("runner calls = %d, want 3 (fail + retry + downstream)", calls)
	}
}

func TestTeamLeaderAggregatesArtifactsAcrossNodes(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build", "test"), "run-team-artifacts")
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.WakeRunflow(ctx, root.ID, task.ID, "test"); err != nil {
		t.Fatalf("Wake: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)

	if _, err := store.ReplaceAcceptanceItems(ctx, task.ID, run.ID, []AcceptanceItemInput{
		{NodeID: "build", Text: "binary", EvidenceClass: AcceptanceArtifact, EvidenceRef: "dist/app.bin"},
		{NodeID: "test", Text: "report", EvidenceClass: AcceptanceArtifact, EvidenceRef: "reports/test.xml"},
		{NodeID: "build", Text: "self claim", EvidenceClass: AcceptanceSelfReport},
	}); err != nil {
		t.Fatalf("ReplaceAcceptanceItems: %v", err)
	}

	items, err := store.ListAcceptanceItems(ctx, task.ID, run.ID)
	if err != nil {
		t.Fatalf("ListAcceptanceItems: %v", err)
	}
	artifacts := map[string]string{}
	for _, item := range items {
		if item.EvidenceClass == AcceptanceArtifact {
			artifacts[item.NodeID] = item.EvidenceRef
		}
	}
	if artifacts["build"] != "dist/app.bin" || artifacts["test"] != "reports/test.xml" {
		t.Fatalf("aggregated artifacts = %v, want both node artifacts", artifacts)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// A route decision whose persisted origin is an agent activity belongs to a
// Teammate. It must not borrow the Router's Leader authority to mutate the
// plan; the denial must be persisted on the decision so it is diagnosable after
// the fact.
// A route decision authored by an Agent node asks the Router to start another
// Run. That is delegating outside the node's assigned position in the graph:
// recursive delegation, forbidden to every role. It is denied before any Run is
// created and the diagnostic names the recursion capability.
func TestTeamRouteDecisionOriginRejectsTeammateRecursiveDelegation(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	agentAct := f.activity.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := f.activity.activities.Insert(ctx, agentAct); err != nil {
		t.Fatalf("insert agent activity: %v", err)
	}
	graph := agentGraph("build")
	decision := &RouterDecision{
		ID: "decision-teammate-origin", TaskID: "task-1", RootID: f.rootID,
		UserActivityID: agentAct.ID, TriggerKind: RouterTriggerUserMessage,
		TurnID: "turn-teammate-origin", Status: RouterDecisionApplying,
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionRunWorkflow, Graph: &graph}},
	}
	store := NewRouterStore(f.store.db)
	if err := store.InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	router := f.svc.RouterServiceForRoot(f.rootID)
	if router == nil {
		t.Fatal("router service not configured")
	}
	router.finishRouteTurn(ctx, RouterConfig{MaxActions: 4}, "", nil, decision, RouterAgentResult{}, decision.Actions, 0)

	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("Teammate-origin recursive delegation executed: %d run(s) created", len(runs))
	}
	persisted, err := store.GetDecision(ctx, decision.ID)
	if err != nil {
		t.Fatalf("GetDecision: %v", err)
	}
	if persisted.Status != RouterDecisionFailed {
		t.Fatalf("decision status = %q, want failed", persisted.Status)
	}
	for _, want := range []string{`role="teammate"`, `capability="recursive_delegation"`, `actor="agent:`} {
		if !strings.Contains(persisted.Error, want) {
			t.Fatalf("persisted decision error %q missing %s", persisted.Error, want)
		}
	}
}

// Node dispatch state attributes the work to an Agent node (Teammate). A
// Leader-side gate node dispatched through the node executor is a forbidden
// role/capability combination and must fail closed before any execution.
func TestTeamWorkflowNodeOriginRejectsLeaderExecution(t *testing.T) {
	ctx := context.Background()
	svc, _, store, _, run := newRuntimeHarness(t, agentGraph("build"), "run-team-leader-exec")
	gate := WorkflowNode{ID: "approve", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "approve release"}}
	runflowNode := RunflowNode{ID: "nr-approve", RunID: run.ID, NodeID: gate.ID, Attempt: 1}

	exec, err := svc.PrepareWorkflowNode(ctx, store, run, gate, runflowNode)
	var denied *TeamPermissionDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("gate dispatch err = %v, want TeamPermissionDeniedError", err)
	}
	if denied.Role != TeamRoleLeader || denied.Capability != TeamCapExecuteNode {
		t.Fatalf("denial = %+v, want role=leader capability=execute_node", denied)
	}
	if exec.RunflowNode.ID != "" || exec.Prompt != "" {
		t.Fatalf("denied dispatch produced execution: %+v", exec)
	}
	// The runtime entry point must reject the same state before claiming a row.
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, gate, runflowNode); !errors.As(err, &denied) {
		t.Fatalf("RunWorkflowNodeAttempt err = %v, want TeamPermissionDeniedError", err)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, gate.ID, "", 0, 1); err == nil {
		t.Fatal("denied dispatch persisted a node run row")
	}
}

// ReportResult is a Teammate capability. The terminal-result sinks are the
// authoritative boundary: a Leader-side gate that reaches them must fail closed
// before any row is written. Both the normal finalize entry and the shared
// terminal sink are checked because the worktree success path bypasses one of
// them.
func TestTeamLeaderResultReportDeniedAtFinalizeBoundary(t *testing.T) {
	ctx := context.Background()
	svc, _, store, _, run := newRuntimeHarness(t, agentGraph("build"), "run-team-report-gate")
	gate := WorkflowNode{ID: "approve", Kind: NodeKindHumanGate}
	runflowNode := RunflowNode{ID: "nr-approve-report", RunID: run.ID, NodeID: gate.ID, Attempt: 1}

	var denied *TeamPermissionDeniedError
	if _, err := svc.finalizeWorkflowNodeResult(ctx, store, run, gate, runflowNode, WorkflowNodeResult{Outcome: WorkflowNodeDone}); !errors.As(err, &denied) {
		t.Fatalf("finalizeWorkflowNodeResult err = %v, want TeamPermissionDeniedError", err)
	}
	if denied.Role != TeamRoleLeader || denied.Capability != TeamCapReportResult {
		t.Fatalf("finalize denial = %+v, want role=leader capability=report_result", denied)
	}

	denied = nil
	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, run, gate, runflowNode, RunflowNodeFail,
		WorkflowEventNodeFailed, map[string]any{"error": "boom"}, "boom"); !errors.As(err, &denied) {
		t.Fatalf("finishWorkflowNodeAttempt err = %v, want TeamPermissionDeniedError", err)
	}
	if denied.Role != TeamRoleLeader || denied.Capability != TeamCapReportResult {
		t.Fatalf("finish denial = %+v, want role=leader capability=report_result", denied)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, gate.ID, "", 0, 1); err == nil {
		t.Fatal("denied result report persisted a node run row")
	}
}
