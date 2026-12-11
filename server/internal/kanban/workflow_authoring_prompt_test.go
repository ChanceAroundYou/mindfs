package kanban

import (
	"strings"
	"testing"
)

func TestValidateWorkflowDefinitionForAuthoringRequiresAgentPrompt(t *testing.T) {
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "a", Kind: NodeKindAgent},
			{ID: "b", Kind: NodeKindAgent, Params: map[string]any{"prompt": "  "}},
		},
		Edges: []WorkflowEdge{{From: "a", To: "b"}},
	}
	err := ValidateWorkflowDefinitionForAuthoring(graph)
	if err == nil || !strings.Contains(err.Error(), "params.prompt") {
		t.Fatalf("want params.prompt error, got %v", err)
	}

	graph.Nodes[0].Params = map[string]any{"prompt": "{previous_input}"}
	graph.Nodes[1].Params = map[string]any{"prompt": "second"}
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		t.Fatalf("prompted graph rejected: %v", err)
	}
}

func TestValidateWorkflowDefinitionForAuthoringRequiresLoopAgentPrompt(t *testing.T) {
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{{
			ID:   "loop",
			Kind: NodeKindLoop,
			Params: map[string]any{
				"max_iterations":  float64(2),
				"exit_expression": "result.done == true",
				"graph": map[string]any{
					"nodes": []any{map[string]any{"id": "inner", "kind": NodeKindAgent}},
				},
			},
		}},
	}
	err := ValidateWorkflowDefinitionForAuthoring(graph)
	if err == nil || !strings.Contains(err.Error(), "params.prompt") {
		t.Fatalf("want inner params.prompt error, got %v", err)
	}
}
