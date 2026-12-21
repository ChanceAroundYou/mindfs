package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 三个只读事实工具（inspect_task / list_workflows / inspect_node）的派发测试：
// 它们从 brief 现查、不写动作；注册与命名由 golden surface 测试钉住，这里钉
// 「调得到、输出形状对、缺上下文时显式报错」。

func TestRouterInspectTaskToolReportsFacts(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{
			ID: "task-1", Name: "修登录", Status: "waiting_user",
			WorktreePresent: true, MainSessionPresent: true,
		},
		LatestRun: &RouterBriefRun{
			ID: "run-1", Outcome: "waiting_user", Status: "waiting_user",
			NodeSummary:      map[string]int{"success": 1, "waiting_user": 1},
			FailedNodes:      []string{"verify"},
			WaitingUserNodes: []string{"verify"},
		},
	}
	env := &routerToolEnv{brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_inspect_task")
	raw, err := tool.Handler(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var out struct {
		Task RouterBriefTask `json:"task"`
		Run  *RouterBriefRun `json:"run"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if out.Task.ID != "task-1" || out.Task.Name != "修登录" || out.Task.Status != "waiting_user" {
		t.Fatalf("task facts = %+v", out.Task)
	}
	if !out.Task.WorktreePresent || !out.Task.MainSessionPresent {
		t.Fatalf("presence flags = %+v", out.Task)
	}
	if out.Run == nil || out.Run.Outcome != "waiting_user" {
		t.Fatalf("run facts = %+v", out.Run)
	}
	if len(out.Run.WaitingUserNodes) != 1 || out.Run.WaitingUserNodes[0] != "verify" {
		t.Fatalf("waiting_user_nodes = %v", out.Run.WaitingUserNodes)
	}
	// 没有任务简报时显式报错，不静默给空对象。
	empty := &routerToolEnv{collector: newRouterTurnCollector(RouterConfig{})}
	if _, err := toolByName(t, empty, "router_inspect_task").Handler(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "没有任务简报") {
		t.Fatalf("no-brief error = %v", err)
	}
	if actions := env.collector.snapshot(); len(actions) != 0 {
		t.Fatalf("read tool must not record actions: %+v", actions)
	}
}

func TestRouterListWorkflowsTool(t *testing.T) {
	brief := &SituationBrief{Workflows: []RouterBriefWorkflow{
		{ID: "wf-1", Name: "默认", Tags: []string{"通用"}},
		{ID: "wf-2", Name: "评审"},
	}}
	env := &routerToolEnv{brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_list_workflows")
	raw, err := tool.Handler(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var out struct {
		Workflows []RouterBriefWorkflow `json:"workflows"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if len(out.Workflows) != 2 {
		t.Fatalf("workflows = %v, want 2", out.Workflows)
	}
	if out.Workflows[0].ID != "wf-1" || out.Workflows[0].Name != "默认" || out.Workflows[1].ID != "wf-2" {
		t.Fatalf("workflow facts = %v", out.Workflows)
	}
	// 目录为空给空数组而不是报错 —— Router 据此判断「没有可复用的图」。
	empty := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	raw, err = toolByName(t, empty, "router_list_workflows").Handler(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("empty handler: %v", err)
	}
	out.Workflows = nil
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if len(out.Workflows) != 0 {
		t.Fatalf("empty catalog = %v, want empty", out.Workflows)
	}
}

func TestRouterInspectNodeTool(t *testing.T) {
	brief := &SituationBrief{LatestRun: &RouterBriefRun{
		ID: "run-1",
		Nodes: []RouterBriefNode{
			{NodeID: "execute", Status: "success", Attempt: 1, Model: "sonnet", Summary: "改完了"},
			{NodeID: "verify", Status: "pending", Model: "sonnet", Actions: []string{"cancel_node", "update_node"}},
		},
	}}
	env := &routerToolEnv{brief: brief, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_inspect_node")
	raw, err := tool.Handler(context.Background(), json.RawMessage(`{"node_id":"verify"}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var out struct {
		Node RouterBriefNode `json:"node"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if out.Node.NodeID != "verify" || out.Node.Status != "pending" || out.Node.Model != "sonnet" {
		t.Fatalf("node facts = %+v", out.Node)
	}
	if len(out.Node.Actions) != 2 || out.Node.Actions[0] != "cancel_node" {
		t.Fatalf("actions = %v", out.Node.Actions)
	}
	// 缺 node_id 与不存在的节点都显式报错；后者要给出本任务的节点清单。
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "node_id") {
		t.Fatalf("missing node_id error = %v", err)
	}
	_, err = tool.Handler(context.Background(), json.RawMessage(`{"node_id":"nope"}`))
	if err == nil || !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "execute") {
		t.Fatalf("unknown node error = %v", err)
	}
	if actions := env.collector.snapshot(); len(actions) != 0 {
		t.Fatalf("read tool must not record actions: %+v", actions)
	}
}