package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func TestRouterInvalidToolDiagnosis(t *testing.T) {
	bindings := newRouterToolBindings()
	called := 0
	bindings.Set([]kanban.RouterToolSpec{{Name: "router_message_user", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}}, Handler: func(context.Context, json.RawMessage) (string, error) { called++; return "", nil }}})
	for _, tc := range []struct{ name, args string }{
		{"DeferredToolPlaceholder", `{}`}, {"router_say", `{}`}, {"router_approve_workflow_save", `{}`}, {"router_reject_workflow_save", `{}`}, {"router_message_user", `{`}, {"router_message_user", `{"approved":true}`},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			_, err := bindings.call(tc.name, t.Context(), json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), "router_message_user") || !strings.Contains(err.Error(), "schema") {
				t.Errorf("missing recovery diagnosis: %v", err)
			}
		})
	}
	if called != 0 {
		t.Errorf("invalid calls reached handler %d times", called)
	}
}

// canonicalRouterToolNames 是与 kanban canonical surface 测试同源的名字。
// SDK 绑定（api 注册给模型的工具句柄）必须与 registry 一一对应：名字、schema、
// handler 三者齐备，旧名一律不在其中。2026-12-21 工具面收敛（计划 24 章）后
// 为 29 个目标工具。
var canonicalRouterToolNames = []string{
	"router_archive_task", "router_unarchive_task",
	"router_stop_runflow", "router_complete_task", "router_update_task", "router_inspect_task",
	"router_schedule_check", "router_inspect_worktree", "router_manage_worktree", "router_finish_worktree",
	"router_read_file", "router_read_git_diff", "router_read_log", "router_read_resource",
	"router_list_workflows", "router_inspect_workflow", "router_edit_workflow", "router_save_as_workflow",
	"router_start_runflow", "router_inspect_runflow", "router_edit_runflow",
	"router_inspect_node", "router_resume_node", "router_cancel_node", "router_interrupt_node",
	"router_reconcile_node", "router_update_node", "router_set_node_session",
	"router_send_to_node", "router_read_node_session", "router_answer_ask",
	"router_message_user", "router_ask_user", "router_stay_silent", "router_request_approval",
}

func TestRouterSDKBindingsMatchRegistry(t *testing.T) {
	specs := kanban.RouterToolSurface()
	seen := map[string]bool{}
	for _, spec := range specs {
		if seen[spec.Name] {
			t.Errorf("duplicate tool name %q", spec.Name)
		}
		seen[spec.Name] = true
		if spec.Handler == nil || spec.InputSchema["type"] != "object" {
			t.Errorf("registry entry %q lacks handler or object schema", spec.Name)
		}
	}
	for _, name := range canonicalRouterToolNames {
		if !seen[name] {
			t.Errorf("registry is missing canonical tool %q", name)
		}
		delete(seen, name)
	}
	if len(seen) != 0 {
		t.Errorf("registry exposes tools outside the canonical surface: %v", seen)
	}
	// 旧名（含中间 canonical 名，以及 2026-12-21 收敛掉的折叠/删除名）不得出现在
	// SDK 绑定里：调旧名解析不到任何 handler，也就不可能触发另一个动作。
	bindings := newRouterToolBindings()
	bindings.Set(specs)
	for _, legacy := range []string{
		"router_say", "router_silent", "router_run_workflow", "router_resume_run", "router_patch_run",
		"router_inspect_run", "router_inspect_run_graph", "router_read_session", "router_repoint_session",
		"router_save_workflow", "router_cancel_run", "router_start_workflow", "router_resume_workflow",
		"router_patch_workflow", "router_inspect_workflow_graph", "router_finish_worktree_legacy",
		"router_pause_task", "router_resume_task", "router_cancel_task",
		"router_set_node_status", "router_reconcile_node_state", "router_deliver_to_active_run",
		"router_rename_task", "router_set_node_model", "router_create_approval",
		"router_request_save_workflow_from_runflow",
		"router_repoint_node_session", "router_message_agent", "router_resume_runflow",
		"router_notify_user", "router_skip_node",
		"router_escalate", "router_record_acceptance", "router_withdraw_comment",
		"router_session_maintenance",
	} {
		if _, err := bindings.call(legacy, context.Background(), json.RawMessage(`{}`)); err == nil {
			t.Errorf("legacy tool name %q resolved to a handler", legacy)
		}
	}
}

// 审批边界：Runflow→Workflow 另存的 approve/reject 只在 CLI/UI，Router 的
// registry 里不存在审批工具；臆造的名字与伪造的字段都到不了任何 handler。
func TestRouterApprovalToolsAbsentFromRouterSurface(t *testing.T) {
	specs := kanban.RouterToolSurface()
	for _, spec := range specs {
		lower := strings.ToLower(spec.Name)
		if strings.Contains(lower, "approve") || strings.Contains(lower, "reject") {
			t.Errorf("router surface exposes approval tool %q", spec.Name)
		}
	}
	bindings := newRouterToolBindings()
	bindings.Set(specs)
	for _, guessed := range []string{
		"router_approve_workflow_save", "router_reject_workflow_save",
		"router_approve", "router_reject", "router_approve_runflow",
	} {
		if _, err := bindings.call(guessed, context.Background(), json.RawMessage(`{"approved":true}`)); err == nil {
			t.Errorf("guessed approval tool %q reached a handler", guessed)
		}
	}
}
