package api

import (
	"errors"
	"testing"
	"time"

	"mindfs/internal/runtimecap"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
)

func TestRuntimeOwnerUsesProjectWithoutExecution(t *testing.T) {
	ctx := t.Context()
	_, svc, root := workflowsHandler(t)
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	rs := svc.RouterServiceForRoot(root)
	if rs == nil {
		t.Fatal("missing router")
	}
	t.Cleanup(rs.Close)
	ref := projectref.ProjectRef{ProjectID: "project", NodeID: "home", RootID: root, RootInstance: "instance", Revision: 1}
	for _, in := range []kanban.EnsureProjectContextInput{{RootID: root, Ref: ref, ContextKey: kanban.ProjectMainContextKey}, {RootID: root, Ref: ref, ContextKey: kanban.ProjectTaskContextKey(detail.Task.ID), OwnerID: kanban.ProjectMainContextKey, TaskID: detail.Task.ID}} {
		if _, err := rs.EnsureProjectContext(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	run := &kanban.Runflow{ID: "run", TaskID: detail.Task.ID, Revision: 1, Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	node, claimed, err := store.ClaimRunflowNode(ctx, kanban.RunflowNode{ID: "node", NodeID: "a", RunID: "run", SessionKey: "reused", Agent: "claude", Status: kanban.RunflowNodePending})
	if err != nil || !claimed {
		t.Fatalf("claim: %v", err)
	}
	if err := store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskStatus(ctx, detail.Task.ID, kanban.StatusRunning, false); err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Kanban: svc}
	id, active := app.WorkerChannel(ctx, agentgw.CallerIdentity{RootID: root, SessionKey: "reused", Agent: "claude"}, "node")
	if active == nil || !active() {
		t.Fatal("worker inactive")
	}
	owner, err := app.ResolveRuntimeOwner(ctx, id)
	if err != nil || owner.OwnerID != kanban.ProjectMainContextKey || owner.RootID != root {
		t.Fatalf("owner %+v: %v", owner, err)
	}
	wrongAgent := id
	wrongAgent.Agent = "codex"
	if _, ok := app.WorkerChannel(ctx, wrongAgent, "node"); ok != nil {
		t.Fatal("session transport must not switch agent")
	}
	if err := store.FinishRunflowNode(ctx, node, kanban.RunflowNodeFail, nil, time.Now(), kanban.WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	id.RunflowID, id.RunflowNodeID, id.TaskID = "", "", ""
	if contact, err := app.ResolveRuntimeOwner(ctx, id); err != nil || contact.OwnerID != owner.OwnerID {
		t.Fatalf("lost project contact: %v %v", contact, err)
	}
	other := ref
	other.ProjectID = "other"
	if _, err := rs.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root, Ref: other, ContextKey: kanban.ProjectMainContextKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ResolveRuntimeOwner(ctx, id); !errors.Is(err, runtimecap.ErrOwnerUnknown) {
		t.Fatal("guessed ambiguous project owner")
	}
}
