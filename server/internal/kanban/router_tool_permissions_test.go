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

func TestRouterNodeMutationDoesNotRequireSupervisionTurn(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	for _, tool := range env.tools() {
		if tool.RequiresSupervision {
			t.Errorf("node mutation %q must not depend on supervision turn authority", tool.Name)
		}
	}
}
