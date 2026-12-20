package kanban

// Task 9 回归：directExecutor 移除后，动作面与工具面都不得再派发直连执行；
// 监管重试仍经 retry_node → attempt+1 → NodeRunner 跑完（钉住移除不丢恢复）。

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 旧直连动作 kind 落进 applyRouteActionKind 的默认分支：显式「不支持」，
// 不是静默成功，也不是半执行。
func TestDirectRouteActionsAreUnsupported(t *testing.T) {
	f := setupActivityService(t)
	task := Task{ID: "task-1", RootID: f.root.ID}
	decision := &RouterDecision{ID: "dec-direct", RootID: f.root.ID, TaskID: task.ID}
	// 常量已随 direct 路径删除；这里用字面量钉住「旧 kind 进默认分支」的行为。
	for _, kind := range []RouterActionKind{RouterActionKind("retry_direct"), RouterActionKind("settle_direct_reply")} {
		err := f.service.applyRouteActionKind(context.Background(), decision, task, nil,
			&routeApplyState{}, RouterAction{Kind: kind, Seq: 1})
		if err == nil || !strings.Contains(err.Error(), "unsupported action") {
			t.Fatalf("kind %q: err = %v, want unsupported action", kind, err)
		}
	}
}

// Router 工具面不再暴露直连专用工具；节点级 retry_node 是唯一的监管重试入口。
func TestRouterToolSurfaceHasNoDirectTools(t *testing.T) {
	plain := &routerToolEnv{brief: &SituationBrief{Task: RouterBriefTask{ID: "task-1"}}}
	for _, tool := range plain.tools() {
		if tool.Name == "router_retry_direct" || tool.Name == "router_settle_direct_reply" {
			t.Fatalf("direct tool %q is still registered", tool.Name)
		}
	}
}

// 监管重试的端到端钉：失败节点经 retry_node 开新 attempt（attempt+1、链接原行），
// driver 被唤醒并且 NodeRunner 真的跑了新 attempt。
func TestSupervisionRetryNodeCreatesAttemptAndRunsNode(t *testing.T) {
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-retry-pin")
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	actSvc, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	nr := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	if err := store.FinishWorkflowNodeRun(ctx, nr, NodeRunFail,
		map[string]any{"error": "boom"}, time.Now().UTC(), "node_failed", nil); err != nil {
		t.Fatalf("FinishWorkflowNodeRun: %v", err)
	}

	decision := &RouterDecision{ID: "dec-retry", RootID: root.ID, TaskID: task.ID}
	if err := actSvc.applyRouteRetryNode(ctx, decision,
		RouterAction{Kind: RouterActionRetryNode, NodeRunID: nr.ID, Seq: 1}); err != nil {
		t.Fatalf("applyRouteRetryNode: %v", err)
	}

	runs, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].ID != nr.ID || runs[0].ExecutionGen != nr.ExecutionGen+1 || runs[0].Attempt != nr.Attempt {
		t.Fatalf("expected in-place retry of %s; rows=%d", nr.ID, len(runs))
	}
	events, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	preserved := false
	for _, ev := range events {
		if ev.NodeRunID == nr.ID && ev.Type == WorkflowEventNodeQueued {
			prev, _ := ev.Payload["previous_output"].(map[string]any)
			if prev["error"] == "boom" {
				preserved = true
			}
		}
	}
	if !preserved {
		t.Fatal("retry discarded failure evidence")
	}
	waitRuntimeStarted(t, runner)
	close(runner.release)
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	if runner.calls() == 0 {
		t.Fatal("NodeRunner never ran the retried attempt")
	}
}
