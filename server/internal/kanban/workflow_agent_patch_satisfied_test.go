package kanban

import "testing"

func TestWorkflowPatchSatisfiedTopLevel(t *testing.T) {
	base := wfDef(wfNode("a", NodeKindNotify), wfNode("b", NodeKindNotify))
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "add", Op: "add_node", Node: &WorkflowNode{ID: "c", Name: "c", Kind: NodeKindNotify}},
		{ID: "update", Op: "update_future_node", Node: &WorkflowNode{ID: "a", Name: "a2", Kind: NodeKindNotify}},
		{ID: "remove", Op: "remove_future_node", NodeID: "b"},
		{ID: "edge", Op: "add_edge", Edge: &WorkflowEdge{From: "a", To: "c"}},
	}}
	if WorkflowPatchSatisfied(base, patch) {
		t.Fatal("unapplied patch reported satisfied")
	}
	applied, _, issues := ApplyWorkflowPatchToGraph(base, patch, nil)
	if len(issues) > 0 {
		t.Fatalf("apply: %+v", issues)
	}
	if !WorkflowPatchSatisfied(applied, patch) {
		t.Fatalf("applied patch not satisfied: %+v", applied)
	}
	partial := WorkflowPatch{Operations: []WorkflowPatchOperation{
		patch.Operations[0],
		{ID: "extra", Op: "add_node", Node: &WorkflowNode{ID: "d", Name: "d", Kind: NodeKindNotify}},
	}}
	if WorkflowPatchSatisfied(applied, partial) {
		t.Fatal("partially applied patch reported satisfied")
	}
}

func TestWorkflowPatchSatisfiedLoopInner(t *testing.T) {
	base := loopPatchBase()
	patch := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "add", Op: "add_node", ParentID: "loop1", Node: &WorkflowNode{ID: "ic", Name: "ic", Kind: NodeKindNotify, Params: map[string]any{"message": "c"}}},
		{ID: "remove", Op: "remove_future_node", ParentID: "loop1", NodeID: "ib"},
		{ID: "edge", Op: "add_edge", ParentID: "loop1", Edge: &WorkflowEdge{From: "ia", To: "ic"}},
	}}
	applied, _, issues := ApplyWorkflowPatchToGraph(base, patch, nil)
	if len(issues) > 0 {
		t.Fatalf("apply: %+v", issues)
	}
	if !WorkflowPatchSatisfied(applied, patch) {
		t.Fatal("inner patch not satisfied after apply")
	}
	ghost := WorkflowPatch{Operations: []WorkflowPatchOperation{
		{ID: "ghost", Op: "add_node", ParentID: "loop1", Node: &WorkflowNode{ID: "ic", Name: "different", Kind: NodeKindNotify}},
	}}
	if WorkflowPatchSatisfied(applied, ghost) {
		t.Fatal("content mismatch reported satisfied")
	}
}
