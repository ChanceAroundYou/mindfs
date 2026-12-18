package kanban

import "testing"

// Regression: a4f92188 moved ordinary comments off the direct chain onto the
// built-in single-node workflow. The direct chain documented "empty selection
// keeps the main session binding"; the built-in graph writes agent only when the
// user picked one, and the execution profile defaults harness (claude) and model
// (sonnet) but leaves agent empty -- so the adapter's CreateSession(Agent: "")
// fails closed with "agent required" and the node dies in ~70ms.
func TestAgentProfileDefaultsAgentWhenNodeSelectsNone(t *testing.T) {
	plain := WorkflowDefinition{}.AgentProfileFor(WorkflowNode{
		ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do"},
	})
	if plain.Agent == "" {
		t.Fatalf("plain profile agent = %q, want a runnable default (adapter rejects empty)", plain.Agent)
	}
	if plain.Agent != plain.Harness {
		t.Fatalf("profile agent = %q, harness = %q, want the same connector", plain.Agent, plain.Harness)
	}
}

// An explicit agent must survive untouched: the global default never overrides it.
func TestAgentProfileKeepsExplicitAgent(t *testing.T) {
	got := WorkflowDefinition{}.AgentProfileFor(WorkflowNode{
		ID: "a", Kind: NodeKindAgent, Params: map[string]any{"prompt": "do", "agent": "codex"},
	})
	if got.Agent != "codex" {
		t.Fatalf("explicit agent = %q, want codex", got.Agent)
	}
}

// The built-in run graph for a plain comment (no agent picked in the composer)
// must resolve to a runnable agent, which is exactly what the session layer
// rejects on.
func TestBuiltinRunGraphResolvesAgentWithoutUserSelection(t *testing.T) {
	graph := builtinWorkflowGraph(TurnSelection{Model: "sonnet"}, "brief")
	profile := graph.AgentProfileFor(graph.Nodes[0])
	if profile.Agent == "" {
		t.Fatalf("built-in graph agent = %q, want a runnable default", profile.Agent)
	}
	if profile.Model != "sonnet" {
		t.Fatalf("built-in graph model = %q, want the selected sonnet", profile.Model)
	}
}
