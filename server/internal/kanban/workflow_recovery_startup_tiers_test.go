package kanban

import (
	"context"
	"testing"
)

// 重启对账的中间档：原会话存在但无法证明「已结束」时，不再一律 unknown。
// 会话此刻仍在回复 → 不重排、不改写，留给巡检按真实终态收口。
func TestStartupRecoveryLiveSessionLeavesRunningRowAlone(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-live", "run-live", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "长任务"}},
		},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-live")
	svc.SetSessionRunningProbe(func(sessionKey string) bool { return sessionKey == "sess-live" })

	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if len(plan.ResumeRunflowNodeIDs) != 0 || len(plan.UnknownTaskIDs) != 0 {
		t.Fatalf("live session must not be requeued or rewritten: %+v", plan)
	}
	got, err := store.RunflowNodeByID(ctx, nr.ID)
	if err != nil {
		t.Fatalf("reload node run: %v", err)
	}
	if got.Status != RunflowNodeRunning {
		t.Fatalf("node run status = %q, want running (health sweep owns it)", got.Status)
	}
}

// 原会话已不在跑、StartedAt 之后工作区零写入 → 没有副作用可重放，可以重排。
func TestStartupRecoveryFoundSessionWithoutWritesRequeues(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-ended", "run-ended", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "只读分析"}},
		},
	})
	svc.SetWorkflowNodeRunner(newRuntimeRunner(-1))
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-ended")

	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if len(plan.ResumeRunflowNodeIDs) != 1 || plan.ResumeRunflowNodeIDs[0] != nr.ID {
		t.Fatalf("resume node runs = %v, want [%s]", plan.ResumeRunflowNodeIDs, nr.ID)
	}
	if len(plan.UnknownTaskIDs) != 0 {
		t.Fatalf("no-write session must not be unknown: %v", plan.UnknownTaskIDs)
	}
	waitRuntimeIdle(t, svc, root.ID, run.TaskID)
}

// 终态任务不会再被驱动：残留的 open 行至少标成 unknown（留事件），任务状态不变。
func TestStartupRecoveryTerminalTaskOpenRowBecomesUnknown(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-done", "run-done", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "完成"}},
		},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-done")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusSuccess, true); err != nil {
		t.Fatalf("mark task success: %v", err)
	}

	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, nil)
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if len(plan.UnknownTaskIDs) != 1 || plan.UnknownTaskIDs[0] != nr.ID {
		t.Fatalf("unknown ids = %v, want [%s]", plan.UnknownTaskIDs, nr.ID)
	}
	got, err := store.RunflowNodeByID(ctx, nr.ID)
	if err != nil {
		t.Fatalf("reload node run: %v", err)
	}
	if got.Status != RunflowNodePending {
		t.Fatalf("node run status = %q, want unknown", got.Status)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("reload task: %v", err)
	}
	if task.Status != StatusSuccess {
		t.Fatalf("terminal task status = %q, want success (startup must not reanimate it)", task.Status)
	}
}
