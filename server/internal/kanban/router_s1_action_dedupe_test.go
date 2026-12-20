package kanban

import "testing"

// S1 D03：同一 Router 决策中完全相同的动作只保留一次。
func TestRouterCollectorDeduplicatesIdenticalActions(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
	say := RouterAction{Kind: RouterActionSay, Body: "开始"}
	message := RouterAction{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "继续"}
	for i := 0; i < 2; i++ {
		if _, err := collector.record(say); err != nil {
			t.Fatalf("record say #%d: %v", i, err)
		}
		if _, err := collector.record(message); err != nil {
			t.Fatalf("record message #%d: %v", i, err)
		}
	}
	if _, err := collector.record(RouterAction{
		Kind: RouterActionMessageAgent, NodeID: "agent-2", Body: "继续",
	}); err != nil {
		t.Fatalf("record distinct target: %v", err)
	}
	if _, err := collector.record(RouterAction{
		Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "不同内容",
	}); err != nil {
		t.Fatalf("record distinct content: %v", err)
	}
	got := collector.snapshot()
	if len(got) != 4 {
		t.Fatalf("snapshot len = %d, want 4: %#v", len(got), got)
	}
	for index, action := range got {
		if action.Seq != index {
			t.Fatalf("seq[%d] = %d, want %d", index, action.Seq, index)
		}
	}
	if got[0].Kind != RouterActionSay || got[1].NodeID != "agent-1" || got[1].Body != "继续" ||
		got[2].NodeID != "agent-2" || got[3].Body != "不同内容" {
		t.Fatalf("deduped actions = %#v", got)
	}
}

func TestRouterCollectorDeduplicatesIdenticalAskUser(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
	ask := RouterAction{
		Kind: RouterActionAskUser, Question: "继续吗？", Options: []string{"是", "否"},
	}
	if _, err := collector.record(ask); err != nil {
		t.Fatalf("record first ask: %v", err)
	}
	if _, err := collector.record(ask); err != nil {
		t.Fatalf("record identical duplicate ask: %v", err)
	}
	got := collector.snapshot()
	if len(got) != 1 || got[0].Kind != RouterActionAskUser || got[0].Question != ask.Question {
		t.Fatalf("snapshot = %#v, want one ask_user", got)
	}
}

func TestNormalizeRouterActionOrderDeduplicatesAcrossKinds(t *testing.T) {
	actions := []RouterAction{
		{Kind: RouterActionSay, Body: "开始"},
		{Kind: RouterActionSay, Body: "开始"},
		{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "继续"},
		{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "继续"},
		{Kind: RouterActionSetNodeStatus, NodeID: "agent-1", Status: RunflowNodeSuccess},
		{Kind: RouterActionSetNodeStatus, NodeID: "agent-1", Status: RunflowNodeSuccess},
		{Kind: RouterActionInterruptNode, NodeID: "agent-1", Reason: "stop"},
		{Kind: RouterActionInterruptNode, NodeID: "agent-1", Reason: "stop"},
		{Kind: RouterActionResumeRun, RunID: "run-1"},
		{Kind: RouterActionResumeRun, RunID: "run-1"},
		{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1", VersionID: "v1"},
		{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1", VersionID: "v1"},
		{Kind: RouterActionCreateApproval, ApprovalAction: "merge",
			ApprovalTarget:  map[string]any{"node": "agent-1"},
			ApprovalPayload: map[string]any{"commit": "abc"}},
		{Kind: RouterActionCreateApproval, ApprovalAction: "merge",
			ApprovalTarget:  map[string]any{"node": "agent-1"},
			ApprovalPayload: map[string]any{"commit": "abc"}},
		{Kind: RouterActionComplete, Summary: "完成"},
		{Kind: RouterActionComplete, Summary: "完成"},
		{Kind: RouterActionMessageAgent, NodeID: "agent-2", Body: "继续"},
		{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "不同内容"},
	}
	got := normalizeRouterActionOrder(actions)
	if len(got) != 10 {
		t.Fatalf("len = %d, want 10: %#v", len(got), got)
	}
	wantKinds := []RouterActionKind{
		RouterActionSay, RouterActionMessageAgent, RouterActionSetNodeStatus,
		RouterActionInterruptNode, RouterActionResumeRun, RouterActionRunWorkflow,
		RouterActionCreateApproval, RouterActionComplete,
		RouterActionMessageAgent, RouterActionMessageAgent,
	}
	for index, want := range wantKinds {
		if got[index].Kind != want {
			t.Fatalf("kind[%d] = %q, want %q (actions=%#v)", index, got[index].Kind, want, got)
		}
		if got[index].Seq != index {
			t.Fatalf("seq[%d] = %d, want %d", index, got[index].Seq, index)
		}
	}
	if got[8].NodeID != "agent-2" || got[9].NodeID != "agent-1" || got[9].Body != "不同内容" {
		t.Fatalf("distinct targets/content were merged: %#v", got)
	}
}

func TestNormalizeRouterActionOrderDeduplicatesCloseAskAndKeepsSequence(t *testing.T) {
	closeAsk := RouterAction{
		Kind: RouterActionAskUser, AnsweredCardID: "card-1",
		Answers: map[string]string{"q_0": "A"},
	}
	got := normalizeRouterActionOrder([]RouterAction{closeAsk, closeAsk})
	if len(got) != 1 || got[0].AnsweredCardID != "card-1" || got[0].Seq != 0 {
		t.Fatalf("duplicate close ask = %#v, want one", got)
	}

	ordered := []RouterAction{
		{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "先"},
		{Kind: RouterActionInterruptNode, NodeID: "agent-1"},
		{Kind: RouterActionMessageAgent, NodeID: "agent-1", Body: "后"},
	}
	got = normalizeRouterActionOrder(ordered)
	if len(got) != 3 {
		t.Fatalf("ordered len = %d, want 3: %#v", len(got), got)
	}
	if got[0].Kind != RouterActionMessageAgent || got[0].Body != "先" ||
		got[1].Kind != RouterActionInterruptNode ||
		got[2].Kind != RouterActionMessageAgent || got[2].Body != "后" {
		t.Fatalf("sequence changed: %#v", got)
	}
}
