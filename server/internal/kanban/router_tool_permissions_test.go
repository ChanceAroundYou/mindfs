package kanban

import "testing"

func TestRouterToolPermissionMetadataIsComplete(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	for _, tool := range env.tools() {
		if err := validateRouterToolMetadata(tool); err != nil {
			t.Errorf("%s: %v", tool.Name, err)
		}
	}
}

func TestRouterNodeMutationRequiresSupervision(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	for _, tool := range env.tools() {
		if tool.Object == RouterToolNode && tool.Mutability == RouterToolMutable && !tool.RequiresSupervision {
			t.Errorf("node mutation %q is missing supervision requirement", tool.Name)
		}
	}
}
