package kanban

import (
	"context"
	"errors"
	"testing"
)

// Workflow Human Gate 的统一审批待办（2026-12-21 起）：driver 停在 waiting_user
// 时落一张 workflow_gate approval 待办；决议只能经统一 answer 端点（或等价的
// ResolveWorkflowHumanGateAs 入口），决议后待办按同一决定收口到终态。

func gateFixture(t *testing.T) (*TaskStore, *Service, Task, *Runflow, RunflowNode) {
	t.Helper()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}}},
	}
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-gate", "run-gate", graph)
	ctx := context.Background()
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	reload, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	nr := RunflowNode{
		ID: runflowNodeID(run.ID, "gate", "", 0), RunID: run.ID, NodeID: "gate",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval,
	}
	if err := store.UpsertRunflowNode(ctx, nr); err != nil {
		t.Fatalf("UpsertRunflowNode: %v", err)
	}
	return store, svc, task, reload, nr
}

func gateAsk(t *testing.T, svc *Service, store *TaskStore, task Task, run *Runflow, nr RunflowNode) PendingAsk {
	t.Helper()
	node := WorkflowNode{ID: "gate", Name: "上线确认"}
	if err := svc.ensureWorkflowGatePendingAsk(context.Background(), store, run, node, nr, "确认可以上线"); err != nil {
		t.Fatalf("ensureWorkflowGatePendingAsk: %v", err)
	}
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(context.Background(), PendingAskFilter{
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval, TaskID: task.ID,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("want 1 gate ask, got %d", len(asks))
	}
	return asks[0]
}

// 落 waiting_user 即建待办：绑定节点与运行，幂等重放不产生第二张。
func TestEnsureWorkflowGatePendingAskCreatesAndIsIdempotent(t *testing.T) {
	store, svc, task, run, nr := gateFixture(t)
	ctx := context.Background()
	ask := gateAsk(t, svc, store, task, run, nr)
	if ask.Status != PendingAskStatusPending || ask.Kind != PendingAskKindApproval {
		t.Fatalf("ask = %+v, want pending approval", ask)
	}
	if ask.ActionKind != PendingAskActionWorkflowGate || ask.NodeID != "gate" || ask.RunflowID != run.ID {
		t.Fatalf("ask bindings = %+v, want gate/node/run", ask)
	}
	if ask.DecisionID != "wf-gate:"+nr.ID || ask.UserID != publishTestUser {
		t.Fatalf("ask identity = %+v, want wf-gate decision id and test user", ask)
	}
	// 重放：同一节点再 ensure 一次，仍然只有一张。
	if err := svc.ensureWorkflowGatePendingAsk(ctx, store, run, WorkflowNode{ID: "gate", Name: "上线确认"}, nr, "确认可以上线"); err != nil {
		t.Fatalf("re-ensure: %v", err)
	}
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval, TaskID: task.ID,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("re-ensure created %d asks, want still 1", len(asks))
	}
}

// 统一端点驳回：gate 节点取消，待办落 rejected 终态。
func TestAnswerWorkflowHumanGateApprovalRejectCancelsGate(t *testing.T) {
	store, svc, task, run, nr := gateFixture(t)
	ask := gateAsk(t, svc, store, task, run, nr)
	decided, err := svc.AnswerWorkflowHumanGateApproval(context.Background(), task.RootID, task.ID, ask.ID, false, "先不上线", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowHumanGateApproval reject: %v", err)
	}
	if decided.Status != PendingAskStatusRejected {
		t.Fatalf("ask status = %q, want rejected", decided.Status)
	}
	row, err := store.RunflowNodeByKey(context.Background(), run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != RunflowNodeCancelled {
		t.Fatalf("gate node status = %q, want cancelled", row.Status)
	}
}

// 统一端点批准：gate 节点成功，待办按「决议即执行」收口到 executed 终态。
func TestAnswerWorkflowHumanGateApprovalApproveExecutes(t *testing.T) {
	store, svc, task, run, nr := gateFixture(t)
	ask := gateAsk(t, svc, store, task, run, nr)
	decided, err := svc.AnswerWorkflowHumanGateApproval(context.Background(), task.RootID, task.ID, ask.ID, true, "", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowHumanGateApproval approve: %v", err)
	}
	if decided.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status = %q, want executed", decided.Status)
	}
	row, err := store.RunflowNodeByKey(context.Background(), run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != RunflowNodeSuccess {
		t.Fatalf("gate node status = %q, want success", row.Status)
	}
}

// 别的入口先决议：统一待办跟着同一决定收口，用户不会看到两次生效的回答。
func TestGateResolvedElsewhereSettlesUnifiedAsk(t *testing.T) {
	store, svc, task, run, nr := gateFixture(t)
	ask := gateAsk(t, svc, store, task, run, nr)
	// feishu/CLI 等价入口：直接以 approve 决议 gate。
	if _, err := svc.ResolveWorkflowHumanGateAs(context.Background(), task.RootID, task.ID, "gate", "approve", "", "", "cli:other"); err != nil {
		t.Fatalf("ResolveWorkflowHumanGateAs: %v", err)
	}
	stored, err := NewPendingAskStore(store.db).GetPendingAsk(context.Background(), ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if stored.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status after external resolve = %q, want executed", stored.Status)
	}
	// 同决定重放：幂等成功，不二次生效。
	if _, err := svc.AnswerWorkflowHumanGateApproval(context.Background(), task.RootID, task.ID, ask.ID, true, "", publishTestUser); err != nil {
		t.Fatalf("same-decision replay err = %v, want idempotent nil", err)
	}
	// 相反决定：按 AlreadyDecided 拒绝，gate 不被改写。
	if _, err := svc.AnswerWorkflowHumanGateApproval(context.Background(), task.RootID, task.ID, ask.ID, false, "", publishTestUser); !errors.Is(err, ErrWorkflowHumanGateAlreadyDecided) {
		t.Fatalf("opposite-decision answer err = %v, want ErrWorkflowHumanGateAlreadyDecided", err)
	}
	row, err := store.RunflowNodeByKey(context.Background(), run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != RunflowNodeSuccess {
		t.Fatalf("gate node status = %q, want success (reject must not rewrite)", row.Status)
	}
	if got := row.Output["decided_by"]; got != "cli:other" {
		t.Fatalf("gate decision actor after replay = %v, want cli:other", got)
	}
}

// 等待中的 gate 没有待办时，决议入口照样收口（no-op settle），不报错。
func TestResolveGateWithoutAskIsUnaffected(t *testing.T) {
	store, svc, task, run, _ := gateFixture(t)
	if _, err := svc.ResolveWorkflowHumanGateAs(context.Background(), task.RootID, task.ID, "gate", "approve", "", "", ""); err != nil {
		t.Fatalf("ResolveWorkflowHumanGateAs without ask: %v", err)
	}
	row, err := store.RunflowNodeByKey(context.Background(), run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if row.Status != RunflowNodeSuccess {
		t.Fatalf("gate node status = %q, want success", row.Status)
	}
}
