package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// HumanGate 停住时留言不能绕过审批：拒绝并提示去批准/驳回。
func TestActivityService_NewMessageWhileHumanGateWaitsIsRejected(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	f.wireRunLifecycle(t)
	run, _ := f.seedRunState(t, RunflowNodePending, RunflowNodePending, StatusPending)

	running, err := f.tasks.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	running.Graph = WorkflowDefinition{Nodes: []WorkflowNode{{ID: "gate-1", Kind: NodeKindHumanGate}}}
	running.NodeStates = map[string]string{"gate-1": RunflowNodePending}
	if err := f.tasks.SaveRunflow(ctx, running); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
	}
	if err := f.tasks.UpsertRunflowNode(ctx, RunflowNode{
		ID: run.ID + ":gate-1::1:1", RunID: run.ID, NodeID: "gate-1",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval,
		FinishedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertRunflowNode: %v", err)
	}

	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "先跳过审批", CommentWorkflowChoiceEmpty, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if agentAct.Status != ActivityStatusFailed || !strings.Contains(agentAct.Summary, "审批") {
		t.Fatalf("agent reply = %#v, want an approval-pointing refusal", agentAct)
	}
}
