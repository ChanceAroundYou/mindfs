package app

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

func TestApprovalCreatorAdapterForwardsPreconditionAndDecisionConflict(t *testing.T) {
	ctx := context.Background()
	app, svc, _ := setupApprovalRecoveryApp(t)
	store := kanban.NewPendingAskApprovalLifecycle(svc, app.RuntimeUserID)
	adapter := approvalCreatorAdapter{pending: store, app: app}
	precondition := map[string]any{
		"workflow_id":         "wf-1",
		"scope":               "project",
		"base_draft_revision": "rev-1",
	}
	id, err := adapter.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		UserID:       "acct-1",
		OriginNode:   "home",
		OriginRootID: "root-1",
		OriginTaskID: "task-1",
		CallerRole:   "router",
		CallerAgent:  "router",
		Reason:       "publish saved workflow",
		TargetNode:   "home",
		TargetRootID: "root-1",
		ActionKind:   "workflow.publish_global",
		Summary:      "publish workflow globally",
		Payload:      map[string]any{"workflow_id": "wf-1"},
		Precondition: precondition,
		DecisionID:   "dec-1",
	})
	if err != nil {
		t.Fatalf("CreateTaskApproval: %v", err)
	}
	got, err := store.GetTaskApproval(ctx, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !reflect.DeepEqual(got.ActionPrecondition, precondition) {
		t.Fatalf("precondition = %#v, want %#v", got.ActionPrecondition, precondition)
	}
	if got.DecisionID != "dec-1" {
		t.Fatalf("decision_id = %q, want dec-1", got.DecisionID)
	}

	// 同一 decision_id 换请求内容 → 透传 ErrApprovalDecisionConflict，旧行保持不变。
	_, err = adapter.CreateTaskApproval(ctx, kanban.TaskApprovalRequest{
		UserID:       "acct-1",
		OriginNode:   "home",
		OriginRootID: "root-1",
		OriginTaskID: "task-1",
		CallerRole:   "router",
		CallerAgent:  "router",
		Reason:       "publish saved workflow",
		TargetNode:   "home",
		TargetRootID: "root-1",
		ActionKind:   "workflow.publish_global",
		Summary:      "publish workflow globally",
		Payload:      map[string]any{"workflow_id": "wf-1"},
		Precondition: map[string]any{
			"workflow_id":         "wf-1",
			"scope":               "project",
			"base_draft_revision": "rev-2",
		},
		DecisionID: "dec-1",
	})
	if !errors.Is(err, agentgw.ErrApprovalDecisionConflict) {
		t.Fatalf("mismatch err = %v, want ErrApprovalDecisionConflict", err)
	}
	again, err := store.GetTaskApproval(ctx, id)
	if err != nil {
		t.Fatalf("Get after conflict: %v", err)
	}
	if !reflect.DeepEqual(again.ActionPrecondition, precondition) {
		t.Fatalf("stored precondition changed to %#v, want %#v", again.ActionPrecondition, precondition)
	}
}
