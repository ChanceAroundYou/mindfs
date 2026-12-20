package kanban

// I-1 修复的针对性测试：terminate 收会话会杀整棵进程树。同一 Session 绑在多个
// 非终态 NodeRun 上时，那个进程同时在服务兄弟节点——取消其中一个节点不能收掉
// 共享会话，否则兄弟节点的在飞工作被连带摧毁。

import (
	"context"
	"testing"
)

func TestCancelOpenWorkflowNodeRunsKeepsSharedSessionAlive(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "A"}},
		{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "B"}},
		{ID: "c", Kind: NodeKindAgent, Params: map[string]any{"prompt": "C"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-term-shared", "wf-term-shared-run", graph)
	rootID := root.ID

	startWorkflowAgentNode(t, store, run.ID, "a", "sess-shared")
	startWorkflowAgentNode(t, store, run.ID, "b", "sess-shared")
	startWorkflowAgentNode(t, store, run.ID, "c", "sess-unique")

	rec := &recordingTerminator{}
	svc.SetWorkflowNodeTerminatorForRoot(rootID, rec)

	if err := svc.cancelOpenWorkflowNodeRuns(ctx, rootID, store, run.ID, "operator"); err != nil {
		t.Fatalf("cancelOpenWorkflowNodeRuns: %v", err)
	}
	if len(rec.terminated) != 1 || rec.terminated[0] != "sess-unique" {
		t.Fatalf("shared session must survive terminate; terminated=%v", rec.terminated)
	}
}

func TestRouterCancelNodeKeepsSharedSessionAlive(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "A"}},
		{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "B"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-term-router-shared", "wf-term-router-shared-run", graph)
	rootID := root.ID

	nrA := startWorkflowAgentNode(t, store, run.ID, "a", "sess-shared")
	startWorkflowAgentNode(t, store, run.ID, "b", "sess-shared")

	rec := &recordingTerminator{}
	svc.SetWorkflowNodeTerminatorForRoot(rootID, rec)

	if err := svc.CancelWorkflowNodeForRouter(ctx, rootID, run.TaskID, nrA.ID, "router_cancel_node"); err != nil {
		t.Fatalf("CancelWorkflowNodeForRouter: %v", err)
	}
	if len(rec.terminated) != 0 {
		t.Fatalf("shared session must survive router cancel; terminated=%v", rec.terminated)
	}
}
