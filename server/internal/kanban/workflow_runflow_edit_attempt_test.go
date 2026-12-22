package kanban

import (
	"context"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// Runflow 编辑状态迁移（Runflow 改造 2026-12-17）：
// 未完成节点（fail/cancelled/unknown/waiting_user）可编辑，编辑即开新 RunflowNode attempt、
// 保留旧 attempt 与 Session 历史、调度自动继续；running 必须先停；success/skipped 不可变。

func newRunflowEditFixture(t *testing.T) (*Service, *TaskStore, *Runflow, WorkflowNode) {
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
	run := &Runflow{
		ID: "run-edit", TaskID: "task-edit", Version: "wf:v1", Revision: 1,
		Graph:       WorkflowDefinition{Nodes: []WorkflowNode{node}},
		NodeStates:  map[string]string{"build": ""},
		NodeOutputs: map[string]map[string]any{},
		LoopState:   map[string]*LoopState{},
	}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "CreateRunflowAndSetEngine")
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
	run, err := store.RunflowByID(context.Background(), runID)
	must(t, err, "RunflowByID(revision)")
	return run.Revision
}

// 编辑失败节点：保留原节点、旧状态事件与 Session、投影复位、调度可继续。
func TestEditRunflowFailedNodeReschedulesInPlace(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	failed := RunflowNode{
		ID: "nr-f1", RunID: run.ID, NodeID: "build",
		Status: RunflowNodeFail, SessionKey: "sess-fail", Model: "sonnet",
	}
	must(t, store.UpsertRunflowNode(ctx, failed), "UpsertRunflowNode")
	run.NodeStates["build"] = RunflowNodeFail
	must(t, store.SaveRunflow(ctx, run), "SaveRunflow(fail projection)")

	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})); err != nil {
		t.Fatalf("EditRunflowGraph: %v", err)
	}

	reloaded, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "RunflowByID")
	editedNode, ok := workflowNodeByID(reloaded.Graph, "build")
	if !ok || editedNode.Params["prompt"] != "second" {
		t.Fatalf("edited graph not persisted: %+v", reloaded.Graph.Nodes)
	}
	if reloaded.NodeStates["build"] != RunflowNodePending && reloaded.NodeStates["build"] != RunflowNodeRunning {
		t.Fatalf("projection = %q, want pending (or running if already scheduled) so the scheduler picks the node up", reloaded.NodeStates["build"])
	}

	assertEditedNodeRequeued(t, store, failed)
}

// running 节点必须先停才能编辑；停掉（cancelled）后即可编辑并原地重排。
func TestEditRunflowRunningNodeRejectedUntilStopped(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	running := RunflowNode{
		ID: "nr-r1", RunID: run.ID, NodeID: "build",
		Status: RunflowNodeRunning, SessionKey: "sess-run", Model: "sonnet",
	}
	must(t, store.UpsertRunflowNode(ctx, running), "UpsertRunflowNode")
	run.NodeStates["build"] = RunflowNodeRunning
	must(t, store.SaveRunflow(ctx, run), "SaveRunflow(running projection)")

	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); !errors.Is(err, ErrFrozenNodeEdit) {
		t.Fatalf("editing a running node must fail with ErrFrozenNodeEdit until it is stopped, got %v", err)
	}

	if ok, err := store.CancelRunflowNode(ctx, running, "stop to edit"); err != nil || !ok {
		t.Fatalf("CancelRunflowNode: ok=%v err=%v", ok, err)
	}
	stopped, err := store.RunflowNodeByID(ctx, "nr-r1")
	must(t, err, "RunflowNodeByID(stopped)")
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
	done := RunflowNode{
		ID: "nr-ok", RunID: run.ID, NodeID: "build",
		Status: RunflowNodeSuccess, SessionKey: "sess-ok", Model: "sonnet",
	}
	must(t, store.UpsertRunflowNode(ctx, done), "UpsertRunflowNode")
	run.NodeStates["build"] = RunflowNodeSuccess
	must(t, store.SaveRunflow(ctx, run), "SaveRunflow(success projection)")

	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); !errors.Is(err, ErrFrozenNodeEdit) {
		t.Fatalf("editing a completed node must be rejected with ErrFrozenNodeEdit, got %v", err)
	}
}

// cancelled 节点编辑保留 Session 历史：原地重排不换会话。
func TestEditRunflowCancelledNodeKeepsSessionHistory(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	cancelled := RunflowNode{
		ID: "nr-c1", RunID: run.ID, NodeID: "build",
		Status: RunflowNodeCancelled, SessionKey: "sess-c", Model: "sonnet",
	}
	must(t, store.UpsertRunflowNode(ctx, cancelled), "UpsertRunflowNode")
	run.NodeStates["build"] = RunflowNodeCancelled
	must(t, store.SaveRunflow(ctx, run), "SaveRunflow(cancelled projection)")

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
	must(t, store.UpsertRunflowNode(ctx, RunflowNode{
		ID: "nr-old", RunID: run.ID, NodeID: "build", Status: RunflowNodeRunning,
		SessionKey: "sess-old", Model: "sonnet",
	}), "UpsertRunflowNode(old)")

	second := &Runflow{
		ID: "run-fresh", TaskID: run.TaskID, Version: "wf:v1", Revision: 1,
		Graph: wfDef(wfNode("build", NodeKindAgent)), WorkflowID: "wf-1",
	}
	if err := store.CreateRunflowAndSetEngine(ctx, second); err == nil {
		t.Fatal("second Runflow must be rejected while one is active")
	}

	active, err := store.RunflowNodeByID(ctx, "nr-old")
	must(t, err, "active row")
	must(t, store.FinishRunflowNode(ctx, active, RunflowNodeSuccess, nil, time.Now(), WorkflowEventNodeSucceeded, nil), "finish old")
	if err := store.CreateRunflowAndSetEngine(ctx, second); err != nil {
		t.Fatalf("fresh Runflow after previous ended: %v", err)
	}
	rows, err := store.ListRunflowNodes(ctx, second.ID)
	must(t, err, "ListRunflowNodes(fresh)")
	if len(rows) != 0 {
		t.Fatalf("fresh Runflow inherited %d RunflowNodes", len(rows))
	}
	reloaded, err := store.RunflowByID(ctx, second.ID)
	must(t, err, "RunflowByID(fresh)")
	if reloaded.SessionKey != "" || reloaded.NodeStates["build"] == RunflowNodeSuccess {
		t.Fatalf("fresh Runflow inherited session/state: key=%q states=%v", reloaded.SessionKey, reloaded.NodeStates)
	}
}

// recovery-pending 节点的编辑走同一对账口：会话不在跑时就地重排收口；会话仍在跑时拒绝，
// 不允许待核实的行无限滞留。
func TestEditRunflowRecoveryPendingNodeReconciles(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	ctx := context.Background()
	recovery := RunflowNode{
		ID: "nr-u1", RunID: run.ID, NodeID: "build",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired,
		SessionKey: "sess-u", Model: "sonnet",
	}
	must(t, store.UpsertRunflowNode(ctx, recovery), "UpsertRunflowNode")
	run.NodeStates["build"] = RunflowNodePending
	must(t, store.SaveRunflow(ctx, run), "SaveRunflow(recovery projection)")

	svc.SetSessionRunningProbe(func(string) bool { return true })
	graph := runflowEditedGraph(t, WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "second"}})
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, currentRunRevision(t, store, run.ID), graph); err == nil {
		t.Fatal("editing a recovery-pending node whose session is still running must be rejected")
	}
	svc.SetSessionRunningProbe(nil)

	after, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "RunflowByID(after rejection)")
	if after.Revision != run.Revision || !runflowJSONEqual(after.Graph, run.Graph) {
		t.Fatal("busy session allowed partial edit")
	}
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, after.Revision, graph); err != nil {
		t.Fatal(err)
	}
	assertEditedNodeRequeued(t, store, RunflowNode{ID: "nr-u1", RunID: run.ID, NodeID: "build", Status: RunflowNodePending, SessionKey: "sess-u"})
}

// 状态 × 动作矩阵：briefNodeActions 是 Router 可对节点动作的唯一口径。
func TestNodeActionMatrixByStatus(t *testing.T) {
	agent := WorkflowNode{ID: "build", Kind: NodeKindAgent}
	cases := []struct {
		status string
		reason string
		want   []string
	}{
		{RunflowNodePending, "", []string{"resume_node", "update_node", "cancel_node"}},
		{RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer, []string{"answer_ask", "cancel_node"}},
		{RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, []string{"resume_node", "update_node", "set_node_session"}},
		{RunflowNodeRunning, "", []string{"cancel_node", "interrupt_node", "send_to_node", "update_node", "set_node_session"}},
		{RunflowNodeFail, "", []string{"resume_node", "update_node", "set_node_session"}},
		{RunflowNodeCancelled, "", []string{"resume_node"}},
		{RunflowNodeSuccess, "", []string{"resume_node"}},
		{"", "", []string{"resume_node", "cancel_node", "update_node"}},
	}
	for _, c := range cases {
		got := briefNodeActions(agent, c.status, c.reason, false)
		if !sameStrings(got, c.want) {
			t.Fatalf("status %q reason %q actions = %v, want %v", c.status, c.reason, got, c.want)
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

func assertEditedNodeRequeued(t *testing.T, store *TaskStore, old RunflowNode) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.ListRunflowNodes(ctx, old.RunID)
	must(t, err, "rows")
	if len(rows) != 1 {
		t.Fatalf("want one node, got %d", len(rows))
	}
	n := rows[0]
	if n.ID != old.ID || n.Status != RunflowNodePending && n.Status != RunflowNodeRunning || n.SessionKey != old.SessionKey || n.BindingVersion != old.BindingVersion || n.ExecutionGen != old.ExecutionGen+1 {
		t.Fatalf("unexpected node after edit: %+v", n)
	}
	events, err := store.ListRunflowEvents(ctx, old.RunID)
	must(t, err, "events")
	for _, ev := range events {
		if ev.RunflowNodeID == old.ID && ev.Type == WorkflowEventNodeRequeued && ev.Payload["previous_status"] == old.Status {
			return
		}
	}
	t.Fatalf("missing transition from %s", old.Status)
}
