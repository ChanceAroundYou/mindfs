package kanban

import (
	"context"
	"strings"
	"testing"
)

// 「改 workflow」（改这一轮 Run 的图）与 set_node_model、patch_run 是同一条写入期
// 规矩：模型与 harness 不兼容要在写进去的时候被拒，不能等下一个 attempt 起来才
// 炸（#47 那一类：节点模型写成了另一个 harness 的模型）。这条路径原先只跑结构性
// 校验，兼容的模型能直接落库。
//
// 只判新增或改动的节点：历史节点带着旧字面量不回头判定。
func TestEditWorkflowRunGraphRejectsTheWrongHarnessModel(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-graph-model", "run-graph-model", twoAgentGraph())
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}

	edited := withNodeModel(fresh.Graph, "verify", "gpt-6.1-terra")
	err = store.EditWorkflowRunGraph(ctx, fresh.ID, fresh.Revision, edited)
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("EditWorkflowRunGraph error = %v, want a harness rejection at write time", err)
	}
	got, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	node, ok := got.Graph.node("verify")
	if !ok {
		t.Fatal("verify node missing")
	}
	if model, _ := node.Params["model"].(string); model == "gpt-6.1-terra" {
		t.Fatalf("incompatible model was persisted: %q", model)
	}

	// 换成兼容的档就放行：判的是兼容性，不是一律拦改模型。
	compatible := withNodeModel(fresh.Graph, "verify", "sonnet")
	if err := store.EditWorkflowRunGraph(ctx, fresh.ID, fresh.Revision, compatible); err != nil {
		t.Fatalf("compatible model edit: %v", err)
	}
}

// 新增节点同样在写入期判：它没有历史字面量可豁免。
func TestEditWorkflowRunGraphRejectsTheWrongHarnessModelOnANewNode(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-graph-new-node", "run-graph-new-node", twoAgentGraph())
	fresh, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	added := withNodeModel(fresh.Graph, "verify", "sonnet")
	added.Nodes = append(added.Nodes, WorkflowNode{
		ID: "extra", Kind: NodeKindAgent,
		Params: map[string]any{"prompt": "补一步", "model": "gpt-6.1-terra"},
	})
	added.Edges = append(added.Edges, WorkflowEdge{From: "verify", To: "extra"})

	err = store.EditWorkflowRunGraph(ctx, fresh.ID, fresh.Revision, added)
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("EditWorkflowRunGraph error = %v, want a harness rejection for the added node", err)
	}
}

func withNodeModel(graph WorkflowDefinition, nodeID, model string) WorkflowDefinition {
	out := graph
	out.Nodes = append([]WorkflowNode(nil), graph.Nodes...)
	for i := range out.Nodes {
		if out.Nodes[i].ID != nodeID {
			continue
		}
		params := make(map[string]any, len(out.Nodes[i].Params)+1)
		for k, v := range out.Nodes[i].Params {
			params[k] = v
		}
		params["model"] = model
		out.Nodes[i].Params = params
	}
	return out
}