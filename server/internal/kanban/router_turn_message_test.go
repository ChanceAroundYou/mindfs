package kanban

import (
	"strings"
	"testing"
)

func TestRouterTurnMessageUserTurnIsPlainConversation(t *testing.T) {
	brief := &SituationBrief{
		Version: 1,
		Task:    RouterBriefTask{ID: "task-1", Status: StatusWaitingUser},
		Trigger: RouterBriefTrigger{
			Kind:        RouterTriggerUserMessage,
			UserMessage: &RouterBriefUserMessage{ID: "act-1", Body: "帮我把登录页改好"},
		},
		Delivery: &RouterBriefDelivery{Recommended: "deliver", Nodes: []string{"build"}, Reason: "agent 节点在跑"},
		Execution: &ExecutionObservation{
			SessionAlive:      true,
			Replying:          true,
			IdleSeconds:       3,
			PendingDeliveries: 1,
			PendingComments:   []QueuedComment{{CommentID: "c-1", Status: "queued", Body: "补充一句"}},
		},
		Supervision: &SupervisionObservation{
			OpenNodes: []SupervisionNodeState{{
				NodeID: "build", Status: NodeRunRunning, Attempt: 2,
				Progress: &NodeProgressView{
					LatestText:   "正在改表单",
					Calls:        []string{"edit:web/src/Login.tsx"},
					InFlightTool: "bash",
				},
			}},
		},
		PendingQuestion: &RouterBriefPendingQuestion{
			ActivityID: "ask-1", Question: "选哪种方案？",
			Options: map[string][]string{"q_0": {"方案甲", "方案乙"}},
		},
	}
	msg := routerTurnMessage(brief, false)
	for _, want := range []string{
		"帮我把登录页改好",
		"投递建议：deliver（节点：build）",
		"待答提问卡（activity_id=ask-1）：选哪种方案？",
		"q_0: 方案甲 / 方案乙",
		"[进行中] build running（第 2 次）",
		"最近产出：正在改表单",
		"最近工具调用：edit:web/src/Login.tsx",
		"在途工具：bash",
		"会话存活=是；正在回复=是",
		"待投递留言 c-1（queued）：补充一句",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("turn message missing %q:\n%s", want, msg)
		}
	}
	if !strings.HasPrefix(msg, "帮我把登录页改好") {
		t.Fatalf("user message should lead the turn:\n%s", msg)
	}
	if strings.Contains(msg, `"version"`) || strings.Contains(msg, `"trigger"`) {
		t.Fatalf("turn message must not contain brief JSON:\n%s", msg)
	}
}

func TestRouterTurnMessageFirstTurnCarriesTaskAndWorkflows(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{Status: StatusPending},
		Trigger: RouterBriefTrigger{
			Kind:        RouterTriggerUserMessage,
			UserMessage: &RouterBriefUserMessage{ID: "act-1", Body: "做个新功能"},
		},
		Workflows: []RouterBriefWorkflow{
			{ID: "wf-1", Name: "修复流程", Description: "查 bug 并修", UseCases: []string{"bug 修复"}},
		},
	}
	msg := routerTurnMessage(brief, true)
	for _, want := range []string{
		"【任务开场】",
		"任务：（未命名）（状态：pending）",
		"wf-1：修复流程 —— 查 bug 并修；适用：bug 修复",
		"做个新功能",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("opening message missing %q:\n%s", want, msg)
		}
	}
	// 非首轮不再重发开场。
	if again := routerTurnMessage(brief, false); strings.Contains(again, "【任务开场】") {
		t.Fatalf("non-first turn should not repeat opening:\n%s", again)
	}
}

func TestRouterTurnMessageEventNotification(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{ID: "task-1", Status: StatusRunning},
		Trigger: RouterBriefTrigger{
			Kind: RouterTriggerTurnStalled,
			Ref:  "ev-1",
		},
		Event: &RouterBriefEvent{
			ID:     "ev-1",
			Kind:   string(RouterEventTurnStalled),
			RunID:  "run-1",
			TurnID: "turn-9",
			Payload: map[string]any{
				"node_id":    "build",
				"error":      "no output for 300s",
				"has_output": false,
			},
			Excerpt:          "已经改完 schema，准备跑测试",
			ExcerptTruncated: true,
		},
		Evidence: &RouterBriefEvidence{
			TaskStatus: StatusRunning,
			RunStatus:  "running",
			Nodes: []RouterBriefEvidenceNode{{
				NodeID: "build", Kind: "agent", Status: NodeRunRunning, Attempt: 1,
				OutputExcerpt: "schema updated",
			}},
			OmittedNodes: 2,
			Unverified:   []string{"verify"},
		},
		Budget: &RouterBriefBudget{
			MaxTurns: 20, TurnsUsed: 5, TurnsRemaining: 15, ChainDepth: 1, MaxChainDepth: 4,
		},
	}
	msg := routerTurnMessage(brief, false)
	for _, want := range []string{
		"【事件通知】节点回合卡住",
		"事件 ID：ev-1；类型：turn_stalled；run：run-1；turn：turn-9",
		"事件内容：error=no output for 300s；has_output=false；node_id=build",
		"产出摘录：\n已经改完 schema，准备跑测试",
		"摘录被截断",
		"节点证据（任务状态：running；run 状态：running）",
		"- build[running]（agent，第 1 次）",
		"产出：schema updated",
		"另有 2 个节点未列出",
		"未核实节点：verify",
		"预算：剩余回合 15/20（已用 5），链深 1/4",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("event message missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, `"payload"`) || strings.Contains(msg, `"evidence"`) {
		t.Fatalf("event message must not contain brief JSON:\n%s", msg)
	}
}

func TestRouterTurnMessageCompletionBlockedCarriesItems(t *testing.T) {
	brief := &SituationBrief{
		Task:    RouterBriefTask{ID: "task-1", Status: StatusRunning},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerCompletionBlocked},
		Event:   &RouterBriefEvent{ID: "ev-2", Kind: string(RouterEventCompletionBlocked)},
		Completion: &RouterBriefCompletion{
			Present:     true,
			RepairsUsed: 1,
			RepairsMax:  2,
			CanComplete: false,
			Items: []RouterBriefCompletionItem{
				{ID: "c-1", Label: "测试全过", Pass: false, Detail: "缺少独立复核"},
				{ID: "c-2", Label: "产物存在", Pass: true},
			},
		},
	}
	msg := routerTurnMessage(brief, false)
	for _, want := range []string{
		"【事件通知】收尾被证据门拦截",
		"收尾判定：当前不能收尾（已修复 1/2 次）。",
		"[未通过] 测试全过：缺少独立复核",
		"[通过] 产物存在",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("completion message missing %q:\n%s", want, msg)
		}
	}
}

func TestRouterTurnRepairPromptStandsAlone(t *testing.T) {
	msg := "上一轮给出的动作没有通过校验：bad shape\n请重新给出这一轮的完整动作，不要重复被拒的组合。只调用工具，不要输出解释。"
	if strings.Contains(msg, `"brief"`) || !strings.Contains(msg, "bad shape") {
		t.Fatalf("repair message should be a standalone instruction: %s", msg)
	}
}
