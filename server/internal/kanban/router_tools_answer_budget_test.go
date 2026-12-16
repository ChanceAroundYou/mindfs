package kanban

import (
	"strings"
	"testing"
)

// 现场形态（2026-12-16，P2 wave 4 三设备并行）：三条 lane 同时停在 waiting_user，
// Router 每轮只能答复一条，另外两条一直没人理，它自己把这个限制说成「系统规定」。
// 真正的拦点是 validateRouterActions 把 answer_waiting_node 计进 executions，
// 第二条起撞上「at most one execution action per turn」。
//
// 答复既有停住节点是「把已经停住的推起来」，不是「另开一条执行」，所以不该占
// executions 的名额；与 run_workflow / message_agent / deliver 的互斥照旧保留。

func threeWaitingLanes() *SituationBrief {
	return &SituationBrief{
		Task:    RouterBriefTask{Status: StatusWaitingUser},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		// 全部停在等答复，没有节点在跑 —— 这正是 ActiveExecution.CurrentNodes
		// 为空、答复被允许的前提。
		ActiveExecution: &RouterBriefExecution{Kind: "workflow", Status: StatusWaitingUser},
	}
}

func answerAction(nodeID string, seq int) RouterAction {
	return RouterAction{
		Kind:      RouterActionAnswerWaiting,
		Body:      "按 lane 各自的口径继续",
		NodeRunID: nodeID,
		Seq:       seq,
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

func TestAnswersStillCannotCombineWithNewExecution(t *testing.T) {
	// 互斥的原始意图必须留着：同一轮既答复停住节点、又另开一条执行，说不清主线。
	// 用 message_agent 而不是 run_workflow：后者还要过 workflow 目录可用性检查，
	// 那会把「为什么拒」从互斥规则换成目录问题，测不到这条。
	actions := []RouterAction{
		{Kind: RouterActionMessageAgent, Body: "另开一条主线", Seq: 0},
		answerAction("lane-a", 1),
	}
	err := validateRouterActions(threeWaitingLanes(), actions, RouterConfig{}.Normalized())
	if err == nil {
		t.Fatal("message_agent + answer_waiting_node accepted")
	}
	if !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// 一条 lane 在跑、其余等答复：校验层不再拦答复。目标节点自身的状态由工具层判
// （只认 waiting_user 的最新尝试），在跑的节点不会被答复到。
func TestAnswerAllowedWhileAnotherLaneRuns(t *testing.T) {
	brief := threeWaitingLanes()
	brief.ActiveExecution.CurrentNodes = []RouterBriefNode{{NodeID: "lane-a", Status: NodeRunRunning}}
	if err := validateRouterActions(brief, []RouterAction{answerAction("lane-b", 0)}, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("answer rejected while another lane runs: %v", err)
	}
}

func TestAnswerStillCannotCombineWithCompleteTask(t *testing.T) {
	// 答复会把节点推回 running，同一轮再宣告完成就是把没跑完的活挂在已完成的结论后面。
	actions := []RouterAction{
		answerAction("lane-a", 0),
		{Kind: RouterActionComplete, Summary: "done", Seq: 1},
	}
	err := validateRouterActions(threeWaitingLanes(), actions, RouterConfig{}.Normalized())
	if err == nil {
		t.Fatal("answer_waiting_node + complete_task accepted")
	}
	if !strings.Contains(err.Error(), "cannot be combined with an execution action") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUnknownAndCancelledNodesOfferRestoreNode(t *testing.T) {
	node := WorkflowNode{ID: "repair", Kind: NodeKindAgent}
	for status, want := range map[string]bool{
		NodeRunUnknown:   true,
		NodeRunCancelled: true,
		NodeRunFail:      false,
		NodeRunSuccess:   false,
	} {
		found := false
		for _, a := range briefNodeActions(node, status, false) {
			if a == "restore_node" {
				found = true
			}
		}
		if found != want {
			t.Fatalf("status %s: restore_node offered=%v, want %v (actions=%v)", status, found, want, briefNodeActions(node, status, false))
		}
	}
}
