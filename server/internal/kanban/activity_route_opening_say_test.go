package kanban

import "testing"

// 派发轮必须保留一条开场白（「收到，准备怎么走」），后续重复 progress 仍然收进
// 隐藏通道。旧行为把所有 progress 丢掉，用户只看到节点开跑、看不到 Router 说明。
func TestRouteOpeningSaySurvivesHandoff(t *testing.T) {
	decision := &RouterDecision{Actions: []RouterAction{
		{Seq: 0, Kind: RouterActionSay, Purpose: "progress", Body: "收到，想要的是改登录，用 fix-login 工作流交给 build worker。"},
		{Seq: 1, Kind: RouterActionSay, Purpose: "progress", Body: "已交给执行会话，完成后我会汇总。"},
		{Seq: 2, Kind: RouterActionMessageAgent, Body: "改登录"},
	}}
	visible := func(action RouterAction) bool {
		return !(routeSaySuppressedByHandoff(decision, action) && !isOpeningSay(decision, action))
	}
	if !decisionHasHandoff(decision) {
		t.Fatal("这一轮带 message_agent，必须算转交")
	}
	if !visible(decision.Actions[0]) {
		t.Fatal("首条 say 是开场白，必须可见")
	}
	if visible(decision.Actions[1]) {
		t.Fatal("非开场白的 progress 仍是转交口信，必须收进隐藏通道")
	}
}

// 没有转交动作的回合：progress 照旧可见（心跳与巡检依赖这条）。
func TestRouteProgressVisibleWithoutHandoff(t *testing.T) {
	decision := &RouterDecision{Actions: []RouterAction{
		{Seq: 0, Kind: RouterActionSay, Purpose: "progress", Body: "正在跑测试"},
	}}
	if routeSaySuppressedByHandoff(decision, decision.Actions[0]) {
		t.Fatal("没有执行动作时 progress 不应被抑制")
	}
}

// 重放时首条 say 已经应用过（ClaimAppliedSeq 拒绝），剩下那条 progress 不能因此
// 被误认成开场白。判断按决策内容，不按应用状态。
func TestRouteOpeningSayIsContentBased(t *testing.T) {
	decision := &RouterDecision{Actions: []RouterAction{
		{Seq: 0, Kind: RouterActionRunWorkflow, WorkflowID: "wf"},
		{Seq: 1, Kind: RouterActionSay, Purpose: "progress", Body: "开场白"},
		{Seq: 2, Kind: RouterActionSay, Purpose: "progress", Body: "重复"},
	}}
	if !isOpeningSay(decision, decision.Actions[1]) {
		t.Fatal("seq=1 是决策里的第一条 say，必须算开场白")
	}
	if isOpeningSay(decision, decision.Actions[2]) {
		t.Fatal("seq=2 不是第一条 say")
	}
	if isOpeningSay(decision, decision.Actions[0]) {
		t.Fatal("执行动作不是 say")
	}
	if isOpeningSay(nil, decision.Actions[1]) {
		t.Fatal("没有决策时不存在开场白")
	}
}
