package mindfs

import (
	"context"
	"testing"
)

// 审批必须自己说清「在批什么」（2026-11-19 用户裁定）：节点名 + 审批提示 +
// 上游节点产出的可读摘要。没有上游产出的待办等于让用户盲批。
//
// 活动流已退役：这些事实冻结在 workflow_gate 统一审批待办的载荷里，
// 任务卡与统一 pending-ask 端点都从它派生。
func TestHumanGatePendingAskCarriesNodeNameAndUpstreamSummary(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "build", Name: "代码实现", Kind: NodeKindNotify, Params: map[string]any{"message": "已实现登录页"}},
			{ID: "verify", Name: "验收", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "ship", Kind: NodeKindNotify, Params: map[string]any{"message": "已上线"}},
		},
		Edges: []WorkflowEdge{{From: "build", To: "verify"}, {From: "verify", To: "ship"}},
	}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-gate-context-task", "wf-gate-context-run", graph)
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0)
	if err != nil {
		t.Fatalf("gate node run: %v", err)
	}
	ask := workflowGateAskForTest(t, ctx, store, run.TaskID, gate.NodeID)
	payload := ask.ActionPayload
	if got, _ := payload["node_name"].(string); got != "验收" {
		t.Fatalf("node_name = %q, want the gate node name", got)
	}
	if got, _ := payload["node_id"].(string); got != "verify" || ask.NodeID != "verify" {
		t.Fatalf("payload ids = node_id=%q ask.NodeID=%q, want verify", got, ask.NodeID)
	}
	if got, _ := payload["prompt"].(string); got != "确认可以上线" {
		t.Fatalf("prompt = %q, want the gate prompt", got)
	}
	upstream, _ := payload["upstream"].([]any)
	if len(upstream) != 1 {
		t.Fatalf("upstream = %#v, want exactly the one predecessor", payload["upstream"])
	}
	entry, ok := upstream[0].(map[string]any)
	if !ok {
		t.Fatalf("upstream entry is not an object: %#v", upstream[0])
	}
	if entry["graph_node_id"] != "build" || entry["name"] != "代码实现" || entry["summary"] != "已实现登录页" {
		t.Fatalf("upstream entry = %#v, want build/代码实现/已实现登录页", entry)
	}
}

// 没有名字的旧图不能产出空标题；节点 id 是唯一永远存在的标识。
func TestHumanGatePendingAskFallsBackToNodeID(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "verify", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认"}},
			{ID: "after", Kind: NodeKindNotify, Params: map[string]any{"message": "done"}},
		},
		Edges: []WorkflowEdge{{From: "verify", To: "after"}},
	}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-gate-noname-task", "wf-gate-noname-run", graph)
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0)
	if err != nil {
		t.Fatalf("gate node run: %v", err)
	}
	ask := workflowGateAskForTest(t, ctx, store, run.TaskID, gate.NodeID)
	payload := ask.ActionPayload
	if name, _ := payload["node_name"].(string); name != "" {
		t.Fatalf("node_name = %q, want empty when the graph node has no name", name)
	}
	if _, ok := payload["upstream"]; ok {
		t.Fatalf("upstream = %#v, want it omitted when there is no predecessor", payload["upstream"])
	}
	// 卡片派生的 node_name 退回节点 id，标题不为空。
	tasks, err := store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	for _, task := range tasks {
		if task.ID != run.TaskID {
			continue
		}
		if task.PendingApproval == nil {
			t.Fatalf("pending_approval = nil, want the gate ask projection")
		}
		if task.PendingApproval.NodeName != "verify" || task.PendingApproval.Title == "" {
			t.Fatalf("pending_approval = %+v, want node-id fallback and a non-empty title", task.PendingApproval)
		}
	}
}

// workflowGateAskForTest 取一个 gate 节点当前开放的统一审批待办。
func workflowGateAskForTest(t *testing.T, ctx context.Context, store *TaskStore, taskID, nodeID string) PendingAsk {
	t.Helper()
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval, TaskID: taskID, NodeID: nodeID,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("gate asks = %d, want exactly 1 for node %s", len(asks), nodeID)
	}
	return asks[0]
}
