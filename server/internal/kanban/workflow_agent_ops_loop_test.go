package kanban

import (
	"encoding/json"
	"strings"
	"testing"
)

func wfLoopNode(id string, inner WorkflowDefinition) WorkflowNode {
	n := wfNode(id, NodeKindLoop)
	n.Params["max_iterations"] = 3
	n.Params["exit_expression"] = "inner.done == true"
	n.Params["graph"] = inner
	return n
}

func loopPatchBase() WorkflowDefinition {
	inner := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "ia", Name: "ia", Kind: NodeKindNotify, Params: map[string]any{"message": "a"}},
			{ID: "ib", Name: "ib", Kind: NodeKindNotify, Params: map[string]any{"message": "b"}},
		},
		Edges: []WorkflowEdge{{From: "ia", To: "ib"}},
	}
	base := wfDef(wfNode("start", NodeKindNotify), wfLoopNode("loop1", inner))
	base.Edges = []WorkflowEdge{{From: "start", To: "loop1"}}
	return base
}

func innerGraphOf(t *testing.T, graph WorkflowDefinition, loopID string) WorkflowDefinition {
	t.Helper()
	node, ok := graph.node(loopID)
	if !ok {
		t.Fatalf("loop %q missing", loopID)
	}
	inner, err := workflowLoopGraph(node)
	if err != nil {
		t.Fatalf("inner graph: %v", err)
	}
	return inner
}

func TestWorkflowPatchEditsLoopInnerNode(t *testing.T) {
	base := loopPatchBase()
	added := WorkflowNode{ID: "ic", Name: "ic", Kind: NodeKindNotify, Params: map[string]any{"message": "c"}}
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "op-add", Op: "add_node", ParentID: "loop1", Node: &added},
		{ID: "op-edge", Op: "add_edge", ParentID: "loop1", Edge: &WorkflowEdge{From: "ia", To: "ic"}},
	}}
	graph, diff, issues := ApplyWorkflowPatchToGraph(base, patch, nil)
	if len(issues) > 0 {
		t.Fatalf("apply issues=%+v", issues)
	}
	inner := innerGraphOf(t, graph, "loop1")
	if _, ok := inner.node("ic"); !ok {
		t.Fatalf("inner graph missing added node: %+v", inner.Nodes)
	}
	if len(inner.Edges) != 2 {
		t.Fatalf("inner edges = %+v, want ia->ib and ia->ic", inner.Edges)
	}
	for _, op := range diff.Operations {
		if op.ParentID != "loop1" {
			t.Fatalf("diff op %s parent = %q, want loop1", op.OperationID, op.ParentID)
		}
	}
	// 原始图（base）不能被就地修改。
	if orig := innerGraphOf(t, base, "loop1"); len(orig.Nodes) != 2 {
		t.Fatalf("base graph mutated: %+v", orig.Nodes)
	}
}

func TestWorkflowPatchUpdatesAndRemovesLoopInnerNode(t *testing.T) {
	base := loopPatchBase()
	renamed := WorkflowNode{ID: "ia", Name: "renamed", Kind: NodeKindNotify, Params: map[string]any{"message": "a2"}}
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "op-update", Op: "update_future_node", ParentID: "loop1", Node: &renamed},
		{ID: "op-remove", Op: "remove_future_node", ParentID: "loop1", NodeID: "ib"},
	}}
	graph, _, issues := ApplyWorkflowPatchToGraph(base, patch, nil)
	if len(issues) > 0 {
		t.Fatalf("apply issues=%+v", issues)
	}
	inner := innerGraphOf(t, graph, "loop1")
	node, ok := inner.node("ia")
	if !ok || node.Name != "renamed" || node.Params["message"] != "a2" {
		t.Fatalf("updated inner node = %+v", node)
	}
	if _, ok := inner.node("ib"); ok {
		t.Fatal("removed inner node still present")
	}
	if len(inner.Edges) != 0 {
		t.Fatalf("incident inner edge not removed: %+v", inner.Edges)
	}
}

func TestWorkflowPatchRejectsFrozenLoopAndUnknownParent(t *testing.T) {
	base := loopPatchBase()
	added := WorkflowNode{ID: "ic", Name: "ic", Kind: NodeKindNotify}
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "op-frozen", Op: "add_node", ParentID: "loop1", Node: &added},
	}}
	_, _, issues := ApplyWorkflowPatchToGraph(base, patch, map[string]bool{"loop1": true})
	if len(issues) == 0 {
		t.Fatalf("frozen loop patch accepted: issues=%+v", issues)
	}
	if issue, ok := issueFor(issues, "op-frozen"); !ok || !strings.Contains(issue.Message, "frozen") {
		t.Fatalf("frozen issue = %+v", issues)
	}

	ghost := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "op-ghost", Op: "add_node", ParentID: "nope", Node: &WorkflowNode{ID: "ic", Kind: NodeKindNotify}},
		{ID: "op-notloop", Op: "add_node", ParentID: "start", Node: &WorkflowNode{ID: "id", Kind: NodeKindNotify}},
	}}
	_, _, issues = ApplyWorkflowPatchToGraph(base, ghost, nil)
	if len(issues) < 2 {
		t.Fatalf("bad parent patches accepted: issues=%+v", issues)
	}
}

func TestWorkflowPatchInnerDiffKeepsOuterGraphUntouched(t *testing.T) {
	base := loopPatchBase()
	added := WorkflowNode{ID: "ic", Name: "ic", Kind: NodeKindNotify}
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "op-add", Op: "add_node", ParentID: "loop1", Node: &added},
	}}
	graph, _, issues := ApplyWorkflowPatchToGraph(base, patch, nil)
	if len(issues) > 0 {
		t.Fatalf("apply issues=%+v", issues)
	}
	if len(graph.Nodes) != len(base.Nodes) {
		t.Fatalf("outer nodes changed: %+v", graph.Nodes)
	}
	before, _ := json.Marshal(base)
	after, _ := json.Marshal(graph)
	if string(before) == string(after) {
		t.Fatal("graph did not change")
	}
}
