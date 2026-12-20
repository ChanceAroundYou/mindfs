package kanban

import (
	"strings"
	"testing"
)

func TestRouterCanonicalSurface(t *testing.T) {
	groups := map[RouterToolObject]string{
		"task":     "stop_runflow complete_task rename_task record_acceptance escalate schedule_check session_maintenance finish_worktree message_agent withdraw_comment",
		"workflow": "inspect_workflow edit_workflow request_save_workflow_from_runflow",
		"runflow":  "start_runflow inspect_runflow edit_runflow resume_runflow",
		"node":     "resume_node cancel_node interrupt_node skip_node reconcile_node set_node_model set_node_session send_to_node read_node_session answer_waiting_node repoint_node_session",
		"user":     "message_user ask_user notify_user stay_silent create_approval",
	}
	want := map[string]RouterToolObject{}
	for group, names := range groups {
		for _, name := range strings.Fields(names) {
			want["router_"+name] = group
		}
	}
	prompt := RouterDeveloperInstructions()
	for _, tool := range (&routerToolEnv{}).tools() {
		if group, ok := want[tool.Name]; !ok || group != tool.Object {
			t.Errorf("unexpected or misgrouped tool %s (%s)", tool.Name, tool.Object)
		}
		delete(want, tool.Name)
		if tool.Handler == nil || tool.InputSchema["type"] != "object" || tool.Action == "" || !strings.Contains(prompt, tool.Name) {
			t.Errorf("incomplete surface entry %s", tool.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing tools: %v", want)
	}
}

// legacyRouterToolNames 是 canonical registry 之前的全部旧名（含 Task 1–3 的中间
// canonical 名）。alias 机制已删除：这些名字一律解析不到，调旧名不可能触发
// 任何动作（SDK 侧的诊断在 api 包的 canonical surface 测试里钉）。
var legacyRouterToolNames = []string{
	"router_say", "router_silent",
	"router_run_workflow", "router_resume_run", "router_patch_run",
	"router_inspect_run", "router_inspect_run_graph",
	"router_read_session", "router_repoint_session", "router_save_workflow",
	"router_cancel_run",
	"router_start_workflow", "router_resume_workflow", "router_patch_workflow",
	"router_inspect_workflow_graph",
	"router_pause_task", "router_resume_task", "router_cancel_task",
	"router_set_node_status", "router_reconcile_node_state", "router_deliver_to_active_run",
}

func TestRouterCanonicalSurfaceRejectsLegacyNames(t *testing.T) {
	lookup := routerToolLookup((&routerToolEnv{}).tools())
	for _, name := range legacyRouterToolNames {
		if tool, ok := lookup[name]; ok {
			t.Errorf("legacy name %q still resolves (to %s)", name, tool.Name)
		}
	}
	// 名字唯一：重复声明会打断工具缓存，也让旧名检查失去意义。
	seen := map[string]bool{}
	for _, tool := range (&routerToolEnv{}).tools() {
		if seen[tool.Name] {
			t.Errorf("duplicate tool name %q", tool.Name)
		}
		seen[tool.Name] = true
	}
}
