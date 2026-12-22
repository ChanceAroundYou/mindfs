package kanban

import (
	"testing"
)

// 现场形态（2026-12-16，P2 wave 4 三设备并行）：三条 lane 同时停在 waiting_user，
// Router 每轮只能答复一条，另外两条一直没人理，它自己把这个限制说成「系统规定」。
// 当时的拦点是 validateRouterActions 把 answer_ask 计进 executions，
// 第二条起撞上「at most one execution action per turn」。
//
// 2026-12-17 裁决：答复是「把已经停住的推起来」，不占 executions 名额；流程层
// 的动作互斥整体移除后，答复与 message_agent / run_workflow 同轮也不再拦。
// 本文件只保留仍然成立的边界：节点自身的状态由工具层判（只认 waiting_user 的
// 最新尝试），收口动作仍不许挂在没跑完的活后面。

func threeWaitingLanes() *SituationBrief {
	return &SituationBrief{
		Task:    RouterBriefTask{Status: StatusPending},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		// 全部停在等答复，没有节点在跑 —— 这正是 ActiveExecution.CurrentNodes
		// 为空、答复被允许的前提。
		ActiveExecution: &RouterBriefExecution{Kind: "workflow", Status: StatusPending},
	}
}

func answerAction(nodeID string, seq int) RouterAction {
	return RouterAction{
		Kind:          RouterActionAnswerWaiting,
		Body:          "按 lane 各自的口径继续",
		RunflowNodeID: nodeID,
		Seq:           seq,
	}
}

func TestMultipleAnswersToWaitingNodesAllowedInOneTurn(t *testing.T) {
	actions := []RouterAction{
		answerAction("lane-a", 0),
		answerAction("lane-b", 1),
		answerAction("lane-c", 2),
	}
	if err := validateRouterActions(threeWaitingLanes(), actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("three waiting lanes rejected: %v", err)
	}
}

// 答复与另开主线同轮不再拦：2026-12-17 裁决移除了流程层动作互斥，
// 「说不清主线」交给 Router 自己判断（spec：不用细粒度流程白名单限制流程选择）。
// message_agent 仍要求没有 active execution（CAS/数据完整性守卫），所以这里
// 用无 ActiveExecution 的等待用户简报。
func TestAnswerMayCombineWithNewExecution(t *testing.T) {
	brief := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusPending},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage},
	}
	actions := []RouterAction{
		{Kind: RouterActionMessageAgent, Body: "另开一条主线", Seq: 0},
		answerAction("lane-a", 1),
	}
	if err := validateRouterActions(brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("message_agent + answer_ask rejected: %v", err)
	}
}

// 一条 lane 在跑、其余等答复：校验层不再拦答复。目标节点自身的状态由工具层判
// （只认 waiting_user 的最新尝试），在跑的节点不会被答复到。
func TestAnswerAllowedWhileAnotherLaneRuns(t *testing.T) {
	brief := threeWaitingLanes()
	brief.ActiveExecution.CurrentNodes = []RouterBriefNode{{NodeID: "lane-a", Status: RunflowNodeRunning}}
	if err := validateRouterActions(brief, []RouterAction{answerAction("lane-b", 0)}, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("answer rejected while another lane runs: %v", err)
	}
}

// 答复与收口同轮不再拦（互斥已移除）；但仍有节点的活没跑完时不许收口，
// 这条边界保留：没跑完的活不能挂在已完成的结论后面。
func TestAnswerWithCompleteAllowedOnlyWhenNoRunflowNodes(t *testing.T) {
	actions := []RouterAction{
		answerAction("lane-a", 0),
		{Kind: RouterActionComplete, Summary: "done", Seq: 1},
	}
	if err := validateRouterActions(threeWaitingLanes(), actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("answer_ask + complete_task rejected while nothing runs: %v", err)
	}
	brief := threeWaitingLanes()
	brief.ActiveExecution.CurrentNodes = []RouterBriefNode{{NodeID: "lane-a", Status: RunflowNodeRunning}}
	if err := validateRouterActions(brief, actions, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("complete_task accepted while a node is still running")
	}
}

func TestRecoverableNodesOfferResumeNode(t *testing.T) {
	node := WorkflowNode{ID: "repair", Kind: NodeKindAgent}
	for _, tc := range []struct {
		status, reason string
		want           bool
	}{
		{RunflowNodePending, "", true},                                       // 还没跑也能 resume：检查条件并继续（统一入口）
		{RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, true}, // recovery-pending 可重排
		{RunflowNodeCancelled, "", true},
		{RunflowNodeFail, "", true},
		{RunflowNodeSuccess, "", true},
	} {
		found := false
		for _, a := range briefNodeActions(node, tc.status, tc.reason, false) {
			if a == "resume_node" {
				found = true
			}
		}
		if found != tc.want {
			t.Fatalf("status %s reason %q: resume_node offered=%v, want %v (actions=%v)", tc.status, tc.reason, found, tc.want, briefNodeActions(node, tc.status, tc.reason, false))
		}
	}
}
