package kanban

import (
	"strings"
	"testing"
)

func TestRouterCanonicalSurface(t *testing.T) {
	groups := map[RouterToolObject]string{
		"task":     "archive_task unarchive_task stop_runflow complete_task update_task inspect_task schedule_check inspect_worktree manage_worktree finish_worktree read_file read_git_diff read_log read_resource",
		"workflow": "list_workflows inspect_workflow edit_workflow save_as_workflow",
		"runflow":  "start_runflow inspect_runflow edit_runflow",
		"node":     "inspect_node resume_node cancel_node interrupt_node reconcile_node update_node set_node_session send_to_node read_node_session answer_ask",
		"user":     "message_user ask_user stay_silent request_approval",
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
// canonical 名，以及 2026-12-21 工具面收敛（计划 24 章）折叠或移除的名字）。
// alias 机制已删除：这些名字一律解析不到，调旧名不可能触发任何动作
// （SDK 侧的诊断在 api 包的 canonical surface 测试里钉）。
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
	// 计划 24 章收敛：改名前的旧名。
	"router_rename_task", "router_set_node_model", "router_create_approval",
	"router_request_save_workflow_from_runflow",
	// 计划 24 章收敛：折叠进其它工具的旧名。
	"router_repoint_node_session", "router_message_agent", "router_resume_runflow",
	"router_notify_user", "router_skip_node",
	// 计划 24.4 删除项：没有目标归宿，直接移除。
	"router_escalate", "router_record_acceptance", "router_withdraw_comment",
	"router_session_maintenance",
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
