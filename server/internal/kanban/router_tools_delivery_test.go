package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// deliver 工具必须**在当轮**拒绝没有唯一活动节点的投递，而不是无脑回
// {"status":"recorded"} 等回合结束后再把整条决策 rejected。
//
// 线上动机（2026-11-19 task_2ea72d70e560f8e3）：模型答的是「我希望是A」，
// 上游节点 `input` 停在 waiting_user；deliver 被 recorded，回合末尾
// validateRouterActions 以 "deliver requires exactly one active node, got 0"
// 拒绝整条决策 → fallbackRoute 回落旧路径 → 旧路径把整条 Run 冻结成
// cancelled（`run-be0aa7f7228a67a7` 四个节点全 cancelled，勘察结论全丢）。
//
// 工具错误会直接回给模型（cli 侧 ErrorResult 分支），模型当轮就能改口成
// say/ask_user。所以闸门的判据是「这一轮有没有可投递目标」，而不是「模型
// 有没有权限调这个工具」。

// briefFor 取**真实任务行**建 brief：活动执行段只在任务处于活动状态时才挂，
// 手搓一个 Status 为空的 Task 会让 ActiveExecution 恒 nil，测出的东西没意义。
func briefFor(t *testing.T, store *TaskStore, taskID string) *SituationBrief {
	t.Helper()
	task, err := store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief, err := buildSituationBrief(context.Background(), store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	return brief
}

func TestSendToNodeHandlesBlockedAndNonAgentTargets(t *testing.T) {
	ctx := context.Background()
	handlerOf := func(t *testing.T, env *routerToolEnv, args map[string]any) func() error {
		t.Helper()
		var spec *RouterToolSpec
		for _, candidate := range env.tools() {
			if candidate.Name == "router_send_to_node" {
				spec = &candidate
			}
		}
		if spec == nil {
			t.Fatal("router_send_to_node is not exposed")
		}
		return func() error {
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshal args: %v", err)
			}
			_, err = spec.Handler(ctx, raw)
			return err
		}
	}

	t.Run("blocked_agent_node_explains_ask", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-send-blocked", "run-send-blocked", workflowCommentTestGraph)
		blocked := workflowTopLevelNode(run, run.Graph.Nodes[0])
		blocked.Status = RunflowNodePending
		blocked.PendingReason = RunflowNodePendingReasonAwaitingAnswer
		blocked.SessionKey = "sess-build"
		blocked.Output = map[string]any{"outcome": "blocked", "reason": "等用户选 A 还是 B"}
		if _, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
			RunflowNode: blocked, EventType: WorkflowEventNodeBlocked,
			EventPayload: map[string]any{"outcome": "blocked", "reason": "等用户选 A 还是 B"},
		}); err != nil {
			t.Fatalf("CommitWorkflowNodeTransition: %v", err)
		}
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusPending, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		err := handlerOf(t, &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})},
			map[string]any{"node_id": blocked.NodeID, "body": "我希望是A", "reason": "回答停住的输入节点"})()
		if err == nil {
			t.Fatal("send_to_node against a waiting_user node was recorded instead of rejected")
		}
		if !explainsUndeliverable(err.Error()) || !strings.Contains(err.Error(), "router_answer_ask") {
			t.Fatalf("rejection %q must explain why and point at the answer verb", err.Error())
		}
	})

	t.Run("human_gate_explains_approval", func(t *testing.T) {
		store, svc, run, _ := newWorkflowCommentFixture(t, "task-send-gate", "run-send-gate", humanGateGraph())
		if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
			t.Fatalf("AdvanceRunflow: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		gateID := run.Graph.Nodes[0].ID
		err := handlerOf(t, &routerToolEnv{store: store, brief: brief, collector: newRouterTurnCollector(RouterConfig{})},
			map[string]any{"node_id": gateID, "body": "我希望是A"})()
		if err == nil {
			t.Fatal("send_to_node during HumanGate was recorded instead of rejected")
		}
		if !strings.Contains(err.Error(), "审批") {
			t.Fatalf("rejection %q must point at the approval gate", err.Error())
		}
	})

	t.Run("single_active_node_is_recorded", func(t *testing.T) {
		store, _, run, _ := newWorkflowCommentFixture(t, "task-send-one", "run-send-one", workflowCommentTestGraph)
		startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		brief := briefFor(t, store, run.TaskID)
		collector := newRouterTurnCollector(RouterConfig{})
		if err := handlerOf(t, &routerToolEnv{store: store, brief: brief, collector: collector},
			map[string]any{"node_id": "build", "body": "我希望是A", "reason": "回答停住的输入节点"})(); err != nil {
			t.Fatalf("send_to_node against the single active node: %v", err)
		}
		actions := collector.snapshot()
		if len(actions) != 1 || actions[0].Kind != RouterActionSendToNode || actions[0].NodeID != "build" {
			t.Fatalf("actions = %#v, want one recorded send_to_node", actions)
		}
	})
}
