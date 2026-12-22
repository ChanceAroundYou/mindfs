package kanban

import (
	"context"
	"strings"
	"testing"
)

// S4 / §6.3：send_to_node 是统一的节点通信入口，不再把可用性绑在 supervision
// 观测块上，也要接受尚无会话的待运行节点。
func TestSendToNodeValidationDoesNotRequireSupervision(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{Status: StatusRunning},
		LatestRun: &RouterBriefRun{Nodes: []RouterBriefNode{
			{NodeID: "work", Kind: NodeKindAgent, Status: RunflowNodePending},
			{NodeID: "gate", Kind: NodeKindHumanGate, Status: RunflowNodePending},
		}},
	}
	for _, action := range []RouterAction{
		{Kind: RouterActionSendToNode, NodeID: "work", Body: "先跑测试", Mode: "queue", Seq: 0},
		{Kind: RouterActionSendToNode, NodeID: "work", Body: "改方向", Mode: "interrupt", Seq: 0},
	} {
		if err := validateRouterActions(brief, []RouterAction{action}, RouterConfig{}.Normalized()); err != nil {
			t.Fatalf("send_to_node without supervision rejected: %v", err)
		}
	}
	if err := validateRouterActions(brief, []RouterAction{
		{Kind: RouterActionSendToNode, NodeID: "work", Body: "话", Mode: "bogus", Seq: 0},
	}, RouterConfig{}.Normalized()); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("invalid mode err = %v", err)
	}
	if err := validateRouterActions(brief, []RouterAction{
		{Kind: RouterActionSendToNode, NodeID: "gate", Body: "话", Seq: 0},
	}, RouterConfig{}.Normalized()); err == nil || !strings.Contains(err.Error(), "no agent session") {
		t.Fatalf("human_gate err = %v", err)
	}
}

func TestSendToNodeToolResolvesIdleNodeFromBrief(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{Status: StatusRunning},
		LatestRun: &RouterBriefRun{Nodes: []RouterBriefNode{
			{NodeID: "work", Kind: NodeKindAgent, Status: RunflowNodePending},
		}},
	}
	env := &routerToolEnv{brief: brief, collector: newRouterTurnCollector(RouterConfig{}.Normalized())}
	spec := toolByName(t, env, "router_send_to_node")
	raw := []byte(`{"node_id":"work","body":"继续实现并跑测试","mode":"queue","reason":"下一步"}`)
	reply, err := spec.Handler(context.Background(), raw)
	if err != nil {
		t.Fatalf("router_send_to_node without supervision: %v", err)
	}
	if !strings.Contains(reply, `"delivery":"unconfirmed"`) || !strings.Contains(RouterDeveloperInstructions(), "不代表已送达") {
		t.Fatalf("missing delivery boundary: %s", reply)
	}
	actions := env.collector.actions
	if len(actions) != 1 || actions[0].Kind != RouterActionSendToNode || actions[0].NodeID != "work" || actions[0].Mode != "queue" {
		t.Fatalf("recorded actions = %#v", actions)
	}
	if actions[0].Body != "继续实现并跑测试" || actions[0].Reason != "下一步" {
		t.Fatalf("recorded body/reason = %q/%q", actions[0].Body, actions[0].Reason)
	}
}

func TestSendToNodeStoreQueuesPendingAndQueuedNodesWithoutSession(t *testing.T) {
	for _, status := range []string{RunflowNodePending, RunflowNodePending} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			taskID := "task-s4-" + status
			store, _, run, _ := newWorkflowCommentFixture(t, taskID, "run-s4-"+status, agentGraph("node-1"))
			if err := store.UpdateTaskStatus(ctx, taskID, StatusRunning, false); err != nil {
				t.Fatalf("UpdateTaskStatus: %v", err)
			}
			id := runflowNodeID(run.ID, "node-1", "", 0)
			if _, ok, err := store.ClaimRunflowNode(ctx, RunflowNode{
				ID: id, RunID: run.ID, NodeID: "node-1", Status: status,
			}); err != nil || !ok {
				t.Fatalf("claim node run: ok=%v err=%v", ok, err)
			}
			act, err := store.AppendTaskActivity(ctx, TaskActivity{
				ID: "act-s4-" + status, TaskID: taskID, Type: ActivityTypeSystemEvent,
				Author: "router", Role: "system", Status: ActivityStatusCompleted, Body: "先做这一步",
			})
			if err != nil {
				t.Fatalf("AppendTaskActivity: %v", err)
			}
			req, err := store.DeliverActivityToRunflowNodeSession(ctx, taskID, act.ID, id, "")
			if err != nil {
				t.Fatalf("queue delivery %s: %v", status, err)
			}
			if req.Status != ContinueRequestQueued || req.RunflowNodeID != id {
				t.Fatalf("binding = %+v", req)
			}
			pending, err := store.MessageQueue().ListPending(ctx, taskID)
			if err != nil {
				t.Fatalf("ListPending: %v", err)
			}
			if len(pending) != 1 || pending[0].TargetKind != MessageTargetNode || pending[0].NodeID != "node-1" || pending[0].Body != "先做这一步" {
				t.Fatalf("queued rows = %#v", pending)
			}
		})
	}
}

func TestRouterMessageCannotClaimUnconfirmedDelivery(t *testing.T) {
	env := &routerToolEnv{brief: &SituationBrief{Task: RouterBriefTask{Status: StatusRunning}}, collector: newRouterTurnCollector(RouterConfig{}.Normalized())}
	say := env.sayTool()
	if _, err := say.Handler(context.Background(), []byte(`{"body":"校验码留言已送达执行节点，它会续用原会话。"}`)); err == nil {
		t.Fatal("accepted unconfirmed delivery")
	}
	if _, err := say.Handler(context.Background(), []byte(`{"body":"尚未确认执行节点收到留言。"}`)); err != nil {
		t.Fatal(err)
	}
	if len(env.collector.snapshot()) != 1 {
		t.Fatal("unexpected recorded messages")
	}
}
