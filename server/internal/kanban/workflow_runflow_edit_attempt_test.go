package kanban

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/fs"
)

// Runflow 编辑状态迁移（Runflow 改造 2026-12-17）：
// 未完成节点（fail/cancelled/unknown/waiting_user）可编辑，编辑即开新 NodeRun attempt、
// 保留旧 attempt 与 Session 历史、调度自动继续；running 必须先停；success/skipped 不可变。

func newRunflowEditFixture(t *testing.T) (*Service, *TaskStore, *WorkflowRun, WorkflowNode) {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := NewService(testRoots{root: root})
	store, err := svc.taskStore(root.ID)
	must(t, err, "taskStore")
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if _, err := store.CreateTask(ctx, Task{ID: "task-edit", RootID: root.ID, Status: StatusRunning},
		TaskEvent{ID: "ev-edit", TaskID: "task-edit", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "first"}}
	run := &WorkflowRun{
		ID: "run-edit", TaskID: "task-edit", Version: "wf:v1", Revision: 1,
		Graph:       WorkflowDefinition{Nodes: []WorkflowNode{node}},
		NodeStates:  map[string]string{"build": ""},
		NodeOutputs: map[string]map[string]any{},
		LoopState:   map[string]*LoopState{},
	}
	must(t, store.CreateWorkflowRunAndSetEngine(ctx, run), "CreateWorkflowRunAndSetEngine")
	return svc, store, run, node
}

// runflowEditedGraph 用给定节点原样构图；调用方负责给出目标参数。
func runflowEditedGraph(t *testing.T, node WorkflowNode) WorkflowDefinition {
	t.Helper()
	return WorkflowDefinition{Nodes: []WorkflowNode{node}}
}

// currentRunRevision 取库里的权威修订号：夹具里的投影保存也会推进修订号。
func currentRunRevision(t *testing.T, store *TaskStore, runID string) int {
	t.Helper()
	run, err := store.WorkflowRunByID(context.Background(), runID)
	must(t, err, "WorkflowRunByID(revision)")
	return run.Revision
}

// 编辑失败节点：保留原节点、旧状态事件与 Session、投影复位、调度可继续。
func TestEditRunflowFailedNodeReschedulesInPlace(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	failed := NodeRun{
		ID: "nr-f1", RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: NodeRunFail, SessionKey: "sess-fail", Model: "sonnet",
	}
	must(t, store.UpsertWorkflowNodeRun(ctx, failed), "UpsertWorkflowNodeRun")
	run.NodeStates["build"] = NodeRunFail
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(fail projection)")

	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})); err != nil {
		t.Fatalf("EditRunflowGraph: %v", err)
	}

	reloaded, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "WorkflowRunByID")
	editedNode, ok := workflowNodeByID(reloaded.Graph, "build")
	if !ok || editedNode.Params["prompt"] != "second" {
		t.Fatalf("edited graph not persisted: %+v", reloaded.Graph.Nodes)
	}
	if reloaded.NodeStates["build"] != NodeRunPending && reloaded.NodeStates["build"] != NodeRunRunning {
		t.Fatalf("projection = %q, want pending (or running if already scheduled) so the scheduler picks the node up", reloaded.NodeStates["build"])
	}

	assertEditedNodeRequeued(t, store, failed)
}

// running 节点必须先停才能编辑；停掉（cancelled）后即可编辑并原地重排。
func TestEditRunflowRunningNodeRejectedUntilStopped(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	running := NodeRun{
		ID: "nr-r1", RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: NodeRunRunning, SessionKey: "sess-run", Model: "sonnet",
	}
	must(t, store.UpsertWorkflowNodeRun(ctx, running), "UpsertWorkflowNodeRun")
	run.NodeStates["build"] = NodeRunRunning
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(running projection)")

	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); !errors.Is(err, ErrFrozenNodeEdit) {
		t.Fatalf("editing a running node must fail with ErrFrozenNodeEdit until it is stopped, got %v", err)
	}

	if ok, err := store.CancelWorkflowNodeRun(ctx, running, "stop to edit"); err != nil || !ok {
		t.Fatalf("CancelWorkflowNodeRun: ok=%v err=%v", ok, err)
	}
	stopped, err := store.WorkflowNodeRunByID(ctx, "nr-r1")
	must(t, err, "WorkflowNodeRunByID(stopped)")
	if stopped.SessionKey != "sess-run" {
		t.Fatalf("stop dropped the session binding %q", stopped.SessionKey)
	}
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); err != nil {
		t.Fatalf("EditRunflowGraph after stop: %v", err)
	}
}

// success 节点不可变：编辑被拒，结果与历史不重跑。
func TestEditRunflowCompletedNodeImmutable(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	done := NodeRun{
		ID: "nr-ok", RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: NodeRunSuccess, SessionKey: "sess-ok", Model: "sonnet",
	}
	must(t, store.UpsertWorkflowNodeRun(ctx, done), "UpsertWorkflowNodeRun")
	run.NodeStates["build"] = NodeRunSuccess
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(success projection)")

	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); !errors.Is(err, ErrFrozenNodeEdit) {
		t.Fatalf("editing a completed node must be rejected with ErrFrozenNodeEdit, got %v", err)
	}
}

// cancelled 节点编辑保留 Session 历史：原地重排不换会话。
func TestEditRunflowCancelledNodeKeepsSessionHistory(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	cancelled := NodeRun{
		ID: "nr-c1", RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: NodeRunCancelled, SessionKey: "sess-c", Model: "sonnet",
	}
	must(t, store.UpsertWorkflowNodeRun(ctx, cancelled), "UpsertWorkflowNodeRun")
	run.NodeStates["build"] = NodeRunCancelled
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(cancelled projection)")

	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); err != nil {
		t.Fatalf("EditRunflowGraph after cancel: %v", err)
	}
	assertEditedNodeRequeued(t, store, cancelled)
}

// 每任务至多一个活动 Runflow：第二个创建被拒；旧 Runflow 收口后新 Runflow 从零开始。
func TestFreshRunflowRequiresEndedPreviousAndInheritsNothing(t *testing.T) {
	_, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	must(t, store.UpsertWorkflowNodeRun(ctx, NodeRun{
		ID: "nr-old", RunID: run.ID, NodeID: "build", Attempt: 1, Status: NodeRunSuccess,
		SessionKey: "sess-old", Model: "sonnet",
	}), "UpsertWorkflowNodeRun(old)")

	second := &WorkflowRun{
		ID: "run-fresh", TaskID: run.TaskID, Version: "wf:v1", Revision: 1,
		Graph: wfDef(wfNode("build", NodeKindAgent)), WorkflowID: "wf-1",
	}
	if err := store.CreateWorkflowRunAndSetEngine(ctx, second); err == nil {
		t.Fatal("second Runflow must be rejected while one is active")
	}

	run.NodeStates["build"] = NodeRunSuccess
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(end old)")
	if err := store.CreateWorkflowRunAndSetEngine(ctx, second); err != nil {
		t.Fatalf("fresh Runflow after previous ended: %v", err)
	}
	rows, err := store.ListWorkflowNodeRuns(ctx, second.ID)
	must(t, err, "ListWorkflowNodeRuns(fresh)")
	if len(rows) != 0 {
		t.Fatalf("fresh Runflow inherited %d NodeRuns", len(rows))
	}
	reloaded, err := store.WorkflowRunByID(ctx, second.ID)
	must(t, err, "WorkflowRunByID(fresh)")
	if reloaded.SessionKey != "" || reloaded.NodeStates["build"] == NodeRunSuccess {
		t.Fatalf("fresh Runflow inherited session/state: key=%q states=%v", reloaded.SessionKey, reloaded.NodeStates)
	}
}

// unknown 节点的编辑走同一对账口：会话不在跑时开新 attempt 收口；会话仍在跑时拒绝，
// 不允许 unknown 无限滞留。
func TestEditRunflowUnknownNodeReconciles(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	unknown := NodeRun{
		ID: "nr-u1", RunID: run.ID, NodeID: "build", Attempt: 1,
		Status: NodeRunUnknown, SessionKey: "sess-u", Model: "sonnet",
	}
	must(t, store.UpsertWorkflowNodeRun(ctx, unknown), "UpsertWorkflowNodeRun")
	run.NodeStates["build"] = NodeRunUnknown
	must(t, store.SaveWorkflowRun(ctx, run), "SaveWorkflowRun(unknown projection)")

	svc.SetSessionRunningProbe(func(string) bool { return true })
	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); err == nil {
		t.Fatal("editing an unknown node whose session is still running must be rejected")
	}
	svc.SetSessionRunningProbe(nil)

	after, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "WorkflowRunByID(after rejection)")
	if after.Revision != run.Revision || !runflowJSONEqual(after.Graph, run.Graph) {
		t.Fatal("busy session allowed partial edit")
	}
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, after.Revision, graph); err != nil {
		t.Fatal(err)
	}
	assertEditedNodeRequeued(t, store, NodeRun{ID: "nr-u1", RunID: run.ID, NodeID: "build", Status: NodeRunUnknown, SessionKey: "sess-u"})
}

// 状态 × 动作矩阵：briefNodeActions 是 Router 可对节点动作的唯一口径。
func TestNodeActionMatrixByStatus(t *testing.T) {
	agent := WorkflowNode{ID: "build", Kind: NodeKindAgent}
	cases := []struct {
		status string
		want   []string
	}{
		{NodeRunQueued, []string{"cancel_node"}},
		{NodeRunRunning, []string{"cancel_node", "interrupt_node", "send_to_node"}},
		{NodeRunFail, []string{"resume_node", "set_node_model", "set_node_session", "set_node_status"}},
		{NodeRunCancelled, []string{"resume_node", "set_node_status"}},
		{NodeRunUnknown, []string{"resume_node", "set_node_model", "set_node_session", "set_node_status"}},
		{NodeRunSuccess, []string{"resume_node"}},
		{"", []string{"resume_node", "skip_node", "set_node_model"}},
	}
	for _, c := range cases {
		got := briefNodeActions(agent, c.status, false)
		if !sameStrings(got, c.want) {
			t.Fatalf("status %q actions = %v, want %v", c.status, got, c.want)
		}
	}
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func assertEditedNodeRequeued(t *testing.T, store *TaskStore, old NodeRun) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.ListWorkflowNodeRuns(ctx, old.RunID)
	must(t, err, "rows")
	if len(rows) != 1 {
		t.Fatalf("want one node, got %d", len(rows))
	}
	n := rows[0]
	if n.ID != old.ID || n.Status != NodeRunQueued && n.Status != NodeRunRunning || n.SessionKey != old.SessionKey || n.BindingVersion != old.BindingVersion || n.ExecutionGen != old.ExecutionGen+1 {
		t.Fatalf("unexpected node after edit: %+v", n)
	}
	events, err := store.ListWorkflowRunEvents(ctx, old.RunID)
	must(t, err, "events")
	for _, ev := range events {
		if ev.NodeRunID == old.ID && ev.Type == WorkflowEventNodeRequeued && ev.Payload["previous_status"] == old.Status {
			return
		}
	}
	t.Fatalf("missing transition from %s", old.Status)
}
