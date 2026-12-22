package kanban

// 校验层的针对性测试：interrupt_node 与 send_to_node 只认「本 Run 里正在运行的
// 节点」，且 send_to_node 必须带话。
//
// 钉住的是两件事：
//   - 非 running 的目标被拒。对 queued / success / fail 的行调用打断或送话是空
//     操作，apply 层返回 nil 会让 Router 以为动了什么。
//   - send_to_node 在没有来源留言的回合也能过闸门。deliver 在那种回合直接报错，
//     于是巡检发现问题却只能写给用户、等用户开口 —— 那正是 Router 缺的对话权。

import (
	"strings"
	"testing"
)

func nodeControlBrief(open []SupervisionNodeState) *SituationBrief {
	return &SituationBrief{
		Task:        RouterBriefTask{Status: StatusRunning},
		Trigger:     RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		Supervision: &SupervisionObservation{OpenNodes: open},
	}
}

func TestInterruptNodeAcceptsRunningTargetOnly(t *testing.T) {
	obs := []SupervisionNodeState{
		{NodeID: "a", RunflowNodeID: "nr-a", Status: RunflowNodeRunning, NodeKind: NodeKindAgent},
		{NodeID: "b", RunflowNodeID: "nr-b", Status: RunflowNodePending, NodeKind: NodeKindAgent},
	}
	if err := validateRouterActions(nodeControlBrief(obs),
		[]RouterAction{{Kind: RouterActionInterruptNode, RunflowNodeID: "nr-a", Seq: 0}},
		RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("interrupt on running node rejected: %v", err)
	}
	err := validateRouterActions(nodeControlBrief(obs),
		[]RouterAction{{Kind: RouterActionInterruptNode, RunflowNodeID: "nr-b", Seq: 0}},
		RouterConfig{}.Normalized())
	if err == nil {
		t.Fatal("interrupt on a queued node accepted")
	}
	if !strings.Contains(err.Error(), "not running in this run") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSendToNodeRequiresBodyAndRunningTarget(t *testing.T) {
	obs := []SupervisionNodeState{
		{NodeID: "a", RunflowNodeID: "nr-a", Status: RunflowNodeRunning, NodeKind: NodeKindAgent},
		{NodeID: "gate", RunflowNodeID: "nr-g", Status: RunflowNodeRunning, NodeKind: NodeKindHumanGate},
	}
	if err := validateRouterActions(nodeControlBrief(obs),
		[]RouterAction{{Kind: RouterActionSendToNode, RunflowNodeID: "nr-a", Body: "先跑测试再提交", Seq: 0}},
		RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("send to running node rejected: %v", err)
	}
	err := validateRouterActions(nodeControlBrief(obs),
		[]RouterAction{{Kind: RouterActionSendToNode, RunflowNodeID: "nr-a", Seq: 0}},
		RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "body required") {
		t.Fatalf("empty body err = %v, want body required", err)
	}
	// 关卡节点没有 agent 会话，话送不进去。
	err = validateRouterActions(nodeControlBrief(obs),
		[]RouterAction{{Kind: RouterActionSendToNode, RunflowNodeID: "nr-g", Body: "话", Seq: 0}},
		RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "no agent session") {
		t.Fatalf("human_gate err = %v, want no agent session", err)
	}
}

// 运行期事件回合（run_stalled / turn_interrupted 等）正是「一条 lane 卡住了，
// 先停手或说句话」的现场。在这里拒掉等于让工具在唯一需要它的回合里不可用。
func TestNodeControlAllowedOnRuntimeEventTurnsWithSupervision(t *testing.T) {
	obs := []SupervisionNodeState{
		{NodeID: "a", RunflowNodeID: "nr-a", Status: RunflowNodeRunning, NodeKind: NodeKindAgent},
	}
	brief := nodeControlBrief(obs)
	brief.Trigger = RouterBriefTrigger{Kind: RouterTriggerRunStalled}
	for _, action := range []RouterAction{
		{Kind: RouterActionInterruptNode, RunflowNodeID: "nr-a", Seq: 0},
		{Kind: RouterActionSendToNode, RunflowNodeID: "nr-a", Body: "先跑测试再提交", Seq: 0},
	} {
		if err := validateRouterActions(brief, []RouterAction{action}, RouterConfig{}.Normalized()); err != nil {
			t.Fatalf("%s rejected on a runtime event turn: %v", action.Kind, err)
		}
	}
	// 没有 Run 事实的回合仍然拒 —— 但拒绝依据是任务事实（validateRouterActions
	// 统一校验），不再是「本回合没有监管块」这种来源话术。
	bare := &SituationBrief{Trigger: RouterBriefTrigger{Kind: RouterTriggerRunStalled}}
	err := validateRouterActions(bare, []RouterAction{
		{Kind: RouterActionInterruptNode, RunflowNodeID: "nr-a", Seq: 0},
	}, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "needs a runflow run") {
		t.Fatalf("err = %v, want fact-based run requirement", err)
	}
}

func TestNodeControlToolsAreExposed(t *testing.T) {
	env := &routerToolEnv{collector: newRouterTurnCollector(RouterConfig{}.Normalized())}
	seen := map[string]bool{}
	for _, spec := range env.tools() {
		seen[spec.Name] = true
	}
	for _, name := range []string{"router_interrupt_node", "router_send_to_node"} {
		if !seen[name] {
			t.Fatalf("%s is not exposed to the Router", name)
		}
	}
}

func TestNodeControlAllowedWithoutOriginatingUserActivity(t *testing.T) {
	// 巡检 / 回合结算这类回合没有来源留言。deliver 在那里被拒，于是 Router 只能
	// 把情况写给用户、等用户开口。这两个动作自己落锚点或只对着节点行操作，
	// 不需要来源留言。
	for _, kind := range []RouterActionKind{RouterActionSendToNode, RouterActionInterruptNode} {
		if !routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), kind) {
			t.Fatalf("%s is not allowed without an originating user activity", kind)
		}
	}
}

// 节点控制与收口同轮不再拦：互斥已按 2026-12-17 裁决移除；「有节点在跑时不许
// 收口」的边界由 ActiveExecution 守卫保留（见 TestCompleteTaskRejectedWithOpenNodes）。
func TestNodeControlMayCombineWithCompleteTask(t *testing.T) {
	obs := []SupervisionNodeState{
		{NodeID: "a", RunflowNodeID: "nr-a", Status: RunflowNodeRunning, NodeKind: NodeKindAgent},
	}
	for _, kind := range []RouterActionKind{RouterActionInterruptNode, RouterActionSendToNode} {
		actions := []RouterAction{
			{Kind: RouterActionComplete, Summary: "这一轮做完了", Seq: 0},
			{Kind: kind, RunflowNodeID: "nr-a", Body: "话", Seq: 1},
		}
		if err := validateRouterActions(nodeControlBrief(obs), actions, RouterConfig{}.Normalized()); err != nil {
			t.Fatalf("%s + complete_task rejected: %v", kind, err)
		}
	}
}
