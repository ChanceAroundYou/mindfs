package api

// I-1 修复的接线测试：NodeRun ID 必须一路传到会话层——
//   RunWorkflowNode / SendWorkflowComment → workflowTurnRequest.NodeRunID
//   executeWorkflowTurn → SendMessageInput.TurnOwner（owner 登记进回合注册表）
//   CancelWorkflowNode → CancelSessionTurnInput.TargetOwner（取消按 owner 钉住）
// owner 语义本身在 usecase 层钉住（session_turn_owner_test.go），这里钉住传播。

import (
	"context"
	"testing"

	"mindfs/server/internal/kanban"
)

func TestRunWorkflowNodeForwardsNodeRunID(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	var captured workflowTurnRequest
	app.workflowTurnOverride = func(_ context.Context, req workflowTurnRequest) (string, error) {
		captured = req
		return "做完了", nil
	}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-owner"},
		kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.NodeRun{ID: "nr-owner", RunID: "run-owner", NodeID: "build", Attempt: 1, ExecutionGen: 3, BindingVersion: 2, SessionKey: "sess-owner"})
	if _, err := app.RunWorkflowNode(context.Background(), exec); err != nil {
		t.Fatalf("RunWorkflowNode: %v", err)
	}
	if captured.SettlementOwner == nil || captured.SettlementOwner.ID != captured.NodeRunID || captured.SettlementOwner.ExecutionGen != 3 || captured.SettlementOwner.BindingVersion != 2 {
		t.Fatal("missing settlement identity")
	}
	if captured.NodeRunID != "nr-owner" {
		t.Fatalf("NodeRunID = %q, want nr-owner", captured.NodeRunID)
	}
}

func TestSendWorkflowCommentForwardsNodeRunID(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	var captured workflowTurnRequest
	app.workflowTurnOverride = func(_ context.Context, req workflowTurnRequest) (string, error) {
		captured = req
		return "", nil
	}
	exec := workflowAdapterExec(rootID, kanban.Task{ID: "task-wf-comment"},
		kanban.WorkflowNode{ID: "build", Kind: kanban.NodeKindAgent},
		kanban.NodeRun{ID: "nr-comment", RunID: "run-comment", NodeID: "build", Attempt: 1, ExecutionGen: 3, BindingVersion: 2, SessionKey: "sess-comment"})
	if err := app.SendWorkflowComment(context.Background(), exec, "补充一句"); err != nil {
		t.Fatalf("SendWorkflowComment: %v", err)
	}
	if captured.SettlementOwner == nil || captured.SettlementOwner.ID != captured.NodeRunID || captured.SettlementOwner.ExecutionGen != 3 || captured.SettlementOwner.BindingVersion != 2 {
		t.Fatal("missing settlement identity")
	}
	if captured.NodeRunID != "nr-comment" {
		t.Fatalf("NodeRunID = %q, want nr-comment", captured.NodeRunID)
	}
}

func TestWorkflowNodeCancelInputPinsTargetOwner(t *testing.T) {
	in := workflowNodeCancelInput("root-1", kanban.NodeRun{ID: "nr-x", SessionKey: "sess-x"})
	if in.TargetOwner != "nr-x" {
		t.Fatalf("TargetOwner = %q, want nr-x", in.TargetOwner)
	}
	if in.RootID != "root-1" || in.Key != "sess-x" {
		t.Fatalf("cancel input = %#v, want root-1/sess-x", in)
	}
}
