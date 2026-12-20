package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// RED tests for WP-05/06 — written first, implementation follows.

func wfNode(id, kind string) WorkflowNode {
	params := map[string]any{}
	// Authoring requires agent prompts; tests that need a different prompt
	// overwrite Params explicitly.
	if kind == NodeKindAgent {
		params["prompt"] = "do the step"
	}
	return WorkflowNode{ID: id, Name: id, Kind: kind, Params: params}
}

func wfDef(nodes ...WorkflowNode) WorkflowDefinition {
	return WorkflowDefinition{Nodes: nodes}
}

func TestWorkflowValidateRejectsCycle(t *testing.T) {
	d := wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindAgent))
	d.Edges = []WorkflowEdge{{From: "a", To: "b"}, {From: "b", To: "a"}}
	if err := ValidateWorkflowDefinition(d); err == nil {
		t.Fatal("expected cycle rejection")
	}
}

func TestWorkflowValidateRejectsNestedLoop(t *testing.T) {
	// inner graph containing a Loop node must be rejected
	inner := wfDef(WorkflowNode{ID: "inner-l", Name: "inner", Kind: NodeKindLoop, Params: map[string]any{"max_iterations": 3}})
	loop := wfNode("l", NodeKindLoop)
	loop.Params["max_iterations"] = 5
	loop.Params["exit_expression"] = "inner.output.done == true"
	loop.Params["graph"] = inner
	d := wfDef(loop)
	if err := ValidateWorkflowDefinition(d); err == nil {
		t.Fatal("expected nested loop rejection")
	}
}

func TestLoopMaxIterationsBounds(t *testing.T) {
	// The bound cases carry a complete valid loop, so the only possible reason
	// for rejection is max_iterations itself.
	inner := wfDef(WorkflowNode{ID: "step", Name: "step", Kind: NodeKindNotify, Params: map[string]any{"message": "一轮"}})
	for _, n := range []int{0, 21, -1} {
		d := wfDef(WorkflowNode{ID: "l", Name: "l", Kind: NodeKindLoop, Params: map[string]any{
			"max_iterations": n, "exit_expression": "step.output.message == \"一轮\"", "graph": inner,
		}})
		if err := ValidateWorkflowDefinition(d); err == nil {
			t.Fatalf("expected rejection for max_iterations=%d", n)
		}
	}
	d := wfDef(WorkflowNode{ID: "l", Name: "l", Kind: NodeKindLoop, Params: map[string]any{
		"max_iterations": 5, "exit_expression": "step.output.message == \"一轮\"", "graph": inner,
	}})
	if err := ValidateWorkflowDefinition(d); err != nil {
		t.Fatalf("valid loop rejected: %v", err)
	}
	// Exit expression and inner graph are mandatory, not defaulted.
	for _, missing := range []string{"exit_expression", "graph"} {
		node := WorkflowNode{ID: "l", Kind: NodeKindLoop, Params: map[string]any{
			"max_iterations": 5, "exit_expression": "x.output.done == true", "graph": inner,
		}}
		delete(node.Params, missing)
		if err := ValidateWorkflowDefinition(wfDef(node)); err == nil {
			t.Fatalf("expected rejection when %s is missing", missing)
		}
	}
	// Inner ids share the D6 expression root, so duplicates are ambiguous.
	dupInner := wfDef(WorkflowNode{ID: "l", Name: "same", Kind: NodeKindNotify, Params: map[string]any{"message": "一轮"}})
	dup := wfDef(WorkflowNode{ID: "l", Kind: NodeKindLoop, Params: map[string]any{
		"max_iterations": 5, "exit_expression": "l.output.done == true", "graph": dupInner,
	}})
	if err := ValidateWorkflowDefinition(dup); err == nil {
		t.Fatal("expected rejection for inner id duplicating the loop id")
	}
}

func TestSafeExpressionReadsOnlyJSONFields(t *testing.T) {
	out := map[string]any{"result": map[string]any{"score": float64(90)}, "status": "ok"}
	// allowed: field comparison
	v, err := EvalSafeExpression("result.score >= 80", out)
	if err != nil || v != true {
		t.Fatalf("field expr = %v,%v want true,nil", v, err)
	}
	// forbidden: eval/script/network tokens and function calls
	for _, bad := range []string{`exec("rm")`, "fetch(url)", "eval(x)", "result.score; drop", "system(cmd)"} {
		if _, err := EvalSafeExpression(bad, out); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
}

func TestEngineConditionSelectsRouteAndJoinSkipsUnselected(t *testing.T) {
	// a(cond routes) -> b (route "hit") -> join ; a -> c (route "miss") -> join
	cond := WorkflowNode{ID: "c", Name: "c", Kind: NodeKindCondition,
		Params: map[string]any{"expression": "result.score >= 80", "routes": []any{"hit", "miss"}}}
	d := WorkflowDefinition{Nodes: []WorkflowNode{
		wfNode("start", NodeKindNotify), cond, wfNode("hit", NodeKindNotify), wfNode("miss", NodeKindNotify), wfNode("join", NodeKindNotify),
	}}
	d.Edges = []WorkflowEdge{
		{From: "start", To: "c"},
		{From: "c", To: "hit", Route: "hit"},
		{From: "c", To: "miss", Route: "miss"},
		{From: "hit", To: "join"},
		{From: "miss", To: "join"},
	}
	run := &Runflow{ID: "r1", TaskID: "t1", Revision: 1, Graph: d}
	// simulate: start done, cond evaluated with score 90 -> hit selected
	run.NodeStates = map[string]string{"start": RunflowNodeSuccess, "c": RunflowNodeSuccess}
	run.NodeOutputs = map[string]map[string]any{"c": {"result": map[string]any{"score": float64(90)}}}
	run.SelectedRoutes = map[string]string{"c": "hit"}
	// hit ready, miss must be skipped not blocking
	ready, skipped, err := EngineReadyNodes(run)
	if err != nil {
		t.Fatal(err)
	}
	if !wfContains(ready, "hit") || !wfContains(skipped, "miss") {
		t.Fatalf("ready=%v skipped=%v", ready, skipped)
	}
	// complete hit -> join ready, miss remains skipped
	run.NodeStates["hit"] = RunflowNodeSuccess
	ready, _, err = EngineReadyNodes(run)
	if err != nil {
		t.Fatal(err)
	}
	if !wfContains(ready, "join") {
		t.Fatalf("join should be ready after hit success, ready=%v", ready)
	}
}

func TestEngineLoopExceedsMaxNeedsUser(t *testing.T) {
	run := &Runflow{ID: "r2", TaskID: "t1", Revision: 1,
		Graph:        wfDef(WorkflowNode{ID: "l", Name: "l", Kind: NodeKindLoop, Params: map[string]any{"max_iterations": 2}}),
		NodeStates:   map[string]string{},
		LoopState:    map[string]*LoopState{"l": {Iteration: 2, MaxIterations: 2}},
		LoopExitExpr: map[string]string{"l": "result.done == true"},
	}
	st, err := EngineEvaluateLoop(run, "l", map[string]any{"result": map[string]any{"done": false}})
	if err != nil {
		t.Fatal(err)
	}
	if st != RunflowNodeWaitingUser {
		t.Fatalf("expected waiting_user (needs-user) got %s", st)
	}
}

func TestDraftCASAndPublishRevisionPin(t *testing.T) {
	s := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	d, err := s.CreateDraft(ctx, "wf1", "", "agent", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatal(err)
	}
	if d.ResolvedRevision() != "r1" {
		t.Fatalf("first revision = %s", d.ResolvedRevision())
	}
	// CAS success
	d2, err := s.UpdateDraft(ctx, "wf1", d.ResolvedRevision(), "agent", wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindNotify)))
	if err != nil {
		t.Fatal(err)
	}
	if d2.ResolvedRevision() == "r1" {
		t.Fatal("revision did not advance")
	}
	// CAS conflict with stale base
	if _, err := s.UpdateDraft(ctx, "wf1", "r1", "agent", wfDef()); err == nil {
		t.Fatal("expected CAS conflict")
	}
	// publish must pin exact revision; stale pin rejected
	if _, err := s.PublishDraft(ctx, "wf1", "r1", "user"); err == nil {
		t.Fatal("expected stale publish rejection")
	}
	v, err := s.PublishDraft(ctx, "wf1", d2.ResolvedRevision(), "user")
	if err != nil {
		t.Fatal(err)
	}
	if v.WorkflowID != "wf1" || v.Version == "" {
		t.Fatalf("bad version %+v", v)
	}
	// version immutable: publishing again creates new snapshot, doesn't mutate old
	if _, err := s.GetVersion(ctx, v.Version); err != nil {
		t.Fatal(err)
	}
}

func TestRunRevisionCASAndFrozenNodes(t *testing.T) {
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateTask(ctx, Task{ID: "task-1", RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "e1", TaskID: "task-1", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	graph := wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindNotify))
	run := &Runflow{ID: "run-1", TaskID: "task-1", Revision: 1, Graph: graph, NodeStates: map[string]string{}, NodeOutputs: map[string]map[string]any{}, SelectedRoutes: map[string]string{}, LoopState: map[string]*LoopState{}, LoopExitExpr: map[string]string{}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	run.NodeStates["a"] = RunflowNodeQueued
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatal(err)
	}
	edited := run.Graph
	edited.Nodes = append([]WorkflowNode{}, edited.Nodes...)
	for i := range edited.Nodes {
		if edited.Nodes[i].ID == "a" {
			edited.Nodes[i].Name = "changed"
		}
	}
	if err := store.EditRunflowGraph(ctx, run.ID, run.Revision, edited); err == nil {
		t.Fatal("expected frozen node rejection")
	}
	if err := store.EditRunflowGraph(ctx, run.ID, 999, run.Graph); err != ErrRunConflict {
		t.Fatalf("expected revision conflict, got %v", err)
	}
}

func TestRunSnapshotInlineNoControlLookup(t *testing.T) {
	// Snapshot is embedded in run.Graph; deserializing run alone must suffice.
	run := &Runflow{ID: "r", TaskID: "t", Revision: 1, Graph: wfDef(wfNode("a", NodeKindAgent))}
	b, _ := json.Marshal(run)
	var back Runflow
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Graph.Nodes) != 1 {
		t.Fatal("snapshot not inlined")
	}
}

func TestActiveNodeOutranksFailure(t *testing.T) {
	run := &Runflow{Graph: wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindAgent)), NodeStates: map[string]string{"a": RunflowNodeFail, "b": RunflowNodeRunning}}
	if got := ProjectStatusFromRun(run); got != StatusRunning {
		t.Fatalf("active and failed: %s", got)
	}
	run.NodeStates["b"] = RunflowNodeSuccess
	if got := ProjectStatusFromRun(run); got != StatusFail {
		t.Fatalf("unresolved failure: %s", got)
	}
}

func TestProjectStatusFromRun(t *testing.T) {
	run := &Runflow{Graph: wfDef(wfNode("a", NodeKindHumanGate)), NodeStates: map[string]string{"a": RunflowNodeWaitingUser}}
	if ProjectStatusFromRun(run) != StatusWaitingUser {
		t.Fatalf("human gate should project waiting_user got %s", ProjectStatusFromRun(run))
	}
	run.NodeStates["a"] = RunflowNodeSuccess
	if ProjectStatusFromRun(run) != StatusSuccess {
		t.Fatalf("all success should project success got %s", ProjectStatusFromRun(run))
	}
	// legacy untouched: no run -> empty projection
	if ProjectStatusFromRun(nil) != "" {
		t.Fatal("nil run should project empty (legacy drives status)")
	}
}

// 失败保留在图中，任务回待处理；成功尚待审核，不自动封板。
func TestTaskStatusFromRunLeavesFinishedWorkInReview(t *testing.T) {
	run := &Runflow{Graph: wfDef(wfNode("a", NodeKindAgent)), NodeStates: map[string]string{"a": RunflowNodeSuccess}}
	if got := taskStatusFromRun(run); got != StatusWaitingUser {
		t.Fatalf("finished run = %q, want waiting_user (review before closing)", got)
	}
	run.NodeStates["a"] = RunflowNodeFail
	if got := taskStatusFromRun(run); got != StatusPending {
		t.Fatalf("failed run = %q, want pending (a failed turn is not a closed task)", got)
	}
	run.NodeStates["a"] = RunflowNodeCancelled
	if got := taskStatusFromRun(run); got != StatusPending {
		t.Fatalf("cancelled node = %q, want pending", got)
	}
	run.NodeStates["a"] = RunflowNodeWaitingUser
	if got := taskStatusFromRun(run); got != StatusWaitingUser {
		t.Fatalf("waiting run = %q, want waiting_user", got)
	}
	if got := taskStatusFromRun(nil); got != "" {
		t.Fatalf("nil run = %q, want empty (legacy drives status)", got)
	}
}

func TestSuggestTemplateFromSuccess(t *testing.T) {
	run := &Runflow{ID: "r9", TaskID: "t9", Graph: wfDef(wfNode("a", NodeKindAgent)), NodeStates: map[string]string{"a": RunflowNodeSuccess}}
	sug := SuggestTemplateFromRun(run, "user")
	if sug.Published {
		t.Fatal("suggestion must not auto-publish")
	}
	if sug.SourceRunID != "r9" {
		t.Fatalf("bad suggestion %+v", sug)
	}
	if !strings.Contains(sug.Note, "confirm") {
		t.Fatalf("suggestion should note user confirmation: %s", sug.Note)
	}
}

func newWorkflowStore(dir string) *WorkflowStore {
	return &WorkflowStore{dir: dir, now: func() time.Time { return time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC) }}
}

func wfContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestNodeCancellationDoesNotStopSiblings(t *testing.T) {
	run := &Runflow{Graph: wfDef(wfNode("a", NodeKindAgent), wfNode("b", NodeKindAgent)), NodeStates: map[string]string{"a": RunflowNodeCancelled}}
	for state, want := range map[string]string{RunflowNodeRunning: StatusRunning, RunflowNodeFail: StatusFail, RunflowNodeSuccess: StatusPending} {
		run.NodeStates["b"] = state
		if got := ProjectStatusFromRun(run); got != want {
			t.Errorf("sibling=%s: got %s want %s", state, got, want)
		}
	}
}
