package kanban

import (
	"context"
	"testing"
)

func hashTestGraph(prompt string) WorkflowDefinition {
	return WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": prompt}},
			{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "审"}},
		},
		Edges: []WorkflowEdge{{From: "build", To: "review"}},
	}
}

func TestWorkflowGraphHashIsOrderInsensitiveAndContentSensitive(t *testing.T) {
	a := hashTestGraph("写代码")
	b := hashTestGraph("写代码")
	b.Nodes[0], b.Nodes[1] = b.Nodes[1], b.Nodes[0]
	if WorkflowGraphHash(a) != WorkflowGraphHash(b) {
		t.Fatal("同一张图换节点书写顺序后指纹必须相同")
	}

	changed := hashTestGraph("写别的代码")
	if WorkflowGraphHash(a) == WorkflowGraphHash(changed) {
		t.Fatal("改节点 prompt 后指纹必须变化")
	}

	rewired := hashTestGraph("写代码")
	rewired.Edges = []WorkflowEdge{{From: "review", To: "build"}}
	if WorkflowGraphHash(a) == WorkflowGraphHash(rewired) {
		t.Fatal("改连线后指纹必须变化")
	}

	if WorkflowGraphHash(WorkflowDefinition{}) == WorkflowGraphHash(WorkflowDefinition{Nodes: []WorkflowNode{}}) {
		// nil 与空切片语义相同，指纹也应相同；这里沿用相等作为不变量。
		return
	}
	t.Fatal("nil 与空节点列表必须是同一张图")
}

func TestWorkflowRunPersistsGraphHashAcrossCreateAndEdit(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-graph-hash", "run-graph-hash", hashTestGraph("写代码"))
	loaded, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if want := WorkflowGraphHash(run.Graph); loaded.GraphHash != want || want == "" {
		t.Fatalf("persisted graph_hash = %q, want %q", loaded.GraphHash, want)
	}

	edited := hashTestGraph("写代码")
	edited.Nodes[0].Params["prompt"] = "写代码并自测"
	if err := store.EditWorkflowRunGraph(ctx, run.ID, loaded.Revision, edited); err != nil {
		t.Fatalf("EditWorkflowRunGraph: %v", err)
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if after.GraphHash == loaded.GraphHash {
		t.Fatal("图编辑后必须重算 graph_hash")
	}
	if want := WorkflowGraphHash(edited); after.GraphHash != want {
		t.Fatalf("graph_hash after edit = %q, want %q", after.GraphHash, want)
	}
}
