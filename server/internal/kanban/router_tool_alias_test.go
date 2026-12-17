package kanban

import "testing"

func TestRouterToolAliasesResolveToOneCanonicalAction(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	lookup := routerToolLookup(env.tools())
	for _, pair := range []struct {
		canonical string
		legacy    string
	}{
		{"router_start_workflow", "router_run_workflow"},
		{"router_resume_workflow", "router_resume_run"},
		{"router_patch_workflow", "router_patch_run"},
		{"router_inspect_workflow", "router_inspect_run"},
		{"router_inspect_workflow_graph", "router_inspect_run_graph"},
		{"router_read_node_session", "router_read_session"},
		{"router_message_user", "router_say"},
		{"router_stay_silent", "router_silent"},
	} {
		newTool, ok := lookup[pair.canonical]
		if !ok {
			t.Errorf("canonical tool %q is not registered", pair.canonical)
			continue
		}
		legacyTool, ok := lookup[pair.legacy]
		if !ok {
			t.Errorf("legacy alias %q is not registered", pair.legacy)
			continue
		}
		if newTool.Action != legacyTool.Action {
			t.Errorf("%q and %q dispatch different actions: %q vs %q", pair.canonical, pair.legacy, newTool.Action, legacyTool.Action)
		}
	}
}
