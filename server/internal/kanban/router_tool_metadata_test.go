package kanban

import "testing"

func TestRouterToolsHaveObjectMetadata(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	seen := map[string]bool{}
	for _, tool := range env.tools() {
		if seen[tool.Name] {
			t.Fatalf("duplicate router tool name %q", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Object == "" {
			t.Errorf("router tool %q has no object metadata", tool.Name)
		}
		if tool.Mutability == "" {
			t.Errorf("router tool %q has no mutability metadata", tool.Name)
		}
		if tool.Description == "" || tool.Handler == nil {
			t.Errorf("router tool %q is incomplete", tool.Name)
		}
	}
	if len(seen) < 30 {
		t.Fatalf("expected the complete router surface, got %d tools", len(seen))
	}
}
