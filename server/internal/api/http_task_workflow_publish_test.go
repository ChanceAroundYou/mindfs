package api

import (
	"context"
	"net/http"
	"testing"

	"mindfs/server/internal/kanban"
)

// W3 T2 的传输边界：/workflow-publish 是旧活动卡入口的兼容面 —— 它把
// activity_id 映射到统一审批待办再走同一条决议链；未知/历史卡片 404、非法
// 决定 400。新审批只经统一 answer 端点（见下方案例）。
func TestTaskWorkflowPublishRoute(t *testing.T) {
	handler, _, root, taskID := kanbanHTTPFixture(t)
	path := "/api/tasks/" + taskID + "/workflow-publish"

	code, body := postJSON(t, handler, path, `{"root_id":"`+root.ID+`","activity_id":"nope","decision":"approve"}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown card status=%d body=%s, want 404", code, body)
	}

	code, body = postJSON(t, handler, path, `{"root_id":"`+root.ID+`","activity_id":"nope","decision":"maybe"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("invalid decision status=%d body=%s, want 400", code, body)
	}
}

// 统一 answer 端点把 workflow.publish 审批路由到 kanban 执行链：批准后目录
// 收到冻结快照，待办收敛到 executed；重复批准 409。
func TestTaskPendingAskAnswerRoutesWorkflowPublishApproval(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	workflows := kanban.NewWorkflowStoreAt(t.TempDir())
	f.svc.Workflows = workflows
	f.svc.SetApprovalUserProvider(func() string { return "acct-1" })
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		TaskID: f.taskID, RootID: f.root.ID, Source: kanban.PendingAskSourceActionGate,
		Kind: kanban.PendingAskKindApproval, UserID: "acct-1",
		ActionKind: kanban.PendingAskActionWorkflowPublish, ActionSummary: "把这张图固化进目录",
		ActionPayload: map[string]any{"request": map[string]any{
			"workflow_id": "wf-api", "name": "API 固化", "scope": "project",
			"graph": map[string]any{"nodes": []any{map[string]any{
				"id": "n1", "name": "干活的", "kind": "agent", "params": map[string]any{"prompt": "干点活"},
			}}},
		}},
		DecisionID: "dec-api-1",
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk: %v", err)
	}

	code, body := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"approve"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("approve status=%d body=%v, want 200", code, body)
	}
	askJSON, _ := body["ask"].(map[string]any)
	if askJSON == nil || askJSON["status"] != string(kanban.PendingAskStatusExecuted) {
		t.Fatalf("response ask = %#v, want executed", body["ask"])
	}
	version, err := workflows.GetVersion(context.Background(), "wf-api:v1")
	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if len(version.Graph.Nodes) != 1 {
		t.Fatalf("published nodes = %d, want 1", len(version.Graph.Nodes))
	}

	// 已执行的待办再答必须 409。
	code, _ = postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"approve"}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("second approve status=%d, want 409", code)
	}
}

// 统一 answer 端点把 workflow_gate 审批路由到 human gate 决议：批准后 gate
// 节点成功，待办收敛到 executed。
func TestTaskPendingAskAnswerRoutesWorkflowGateApproval(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ctx := context.Background()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{
		{ID: "gate", Name: "确认", Kind: kanban.NodeKindHumanGate},
	}}
	run := &kanban.Runflow{ID: "run-gate-api", TaskID: f.taskID, Revision: 1, Graph: graph}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	nr := kanban.RunflowNode{
		ID: "run-gate-api:gate::1:1", RunID: run.ID, NodeID: "gate",
		Status: kanban.RunflowNodePending, PendingReason: kanban.RunflowNodePendingReasonAwaitingApproval,
	}
	if _, won, err := store.ClaimRunflowNode(ctx, nr); err != nil || !won {
		t.Fatalf("ClaimRunflowNode: won=%v err=%v", won, err)
	}
	ask, err := f.store.CreatePendingAsk(ctx, kanban.PendingAskCreate{
		TaskID: f.taskID, RootID: f.root.ID, Source: kanban.PendingAskSourceWorkflowGate,
		Kind: kanban.PendingAskKindApproval, UserID: "acct-1", RunflowID: run.ID, NodeID: "gate",
		ActionKind: kanban.PendingAskActionWorkflowGate, ActionSummary: "等待你确认：可以上线吗",
		ActionPayload: map[string]any{"node_id": "gate", "prompt": "可以上线吗"},
		DecisionID:    "wf-gate:run-gate-api:gate::1:1",
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk: %v", err)
	}

	code, body := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"approve"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("approve status=%d body=%v, want 200", code, body)
	}
	askJSON, _ := body["ask"].(map[string]any)
	if askJSON == nil || askJSON["status"] != string(kanban.PendingAskStatusExecuted) {
		t.Fatalf("response ask = %#v, want executed", body["ask"])
	}
	row, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != kanban.RunflowNodeSuccess {
		t.Fatalf("gate node status = %q, want success", row.Status)
	}
}
