package api

import (
	"context"
	"testing"

	"mindfs/server/internal/kanban"
)

// session_id 绑定解析到既有会话；指向不存在会话的绑定显式拒绝，不静默新建。
func TestSessionBindingSourceResolution(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	task := kanban.Task{ID: "task-bind-1", TaskNumber: 7, Name: "绑定任务"}
	node := kanban.WorkflowNode{ID: "build", Name: "实现", Kind: kanban.NodeKindAgent}
	runflowNode := kanban.RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "build", Attempt: 1}

	seed := workflowAdapterExec(rootID, task, node, runflowNode)
	seed.SessionPolicy = kanban.SessionReuseAlwaysNew
	existing, err := app.EnsureWorkflowNodeSession(ctx, seed)
	if err != nil {
		t.Fatalf("seed session: %v", err)
	}

	bound := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-2", RunID: "run-1", NodeID: "build", Attempt: 1})
	bound.BoundSessionKey = existing
	got, err := app.EnsureWorkflowNodeSession(ctx, bound)
	if err != nil || got != existing {
		t.Fatalf("bound resolve = %q err=%v, want %q", got, err, existing)
	}

	missing := workflowAdapterExec(rootID, task, node, kanban.RunflowNode{ID: "nr-3", RunID: "run-1", NodeID: "build", Attempt: 1})
	missing.BoundSessionKey = "sess-no-such-session"
	if _, err := app.EnsureWorkflowNodeSession(ctx, missing); err == nil {
		t.Fatal("missing session_id binding must be rejected, not silently created")
	}
}
