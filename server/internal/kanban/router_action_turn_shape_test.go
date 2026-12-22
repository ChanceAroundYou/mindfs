package kanban

import (
	"context"
	"strings"
	"testing"
)

// S1：`router_ask_user` 可以与一条 `router_message_user` 同轮。
//
// 现场（只读诊断报告 R1）：提示词规则 5 与规则 18 自相矛盾 —— 前者要求提问卡
// 必须先说结论，后者要求提问必须单独。模型照规则 18 写，结论就被动作一起拒掉。
// 现在合法组合是 `[say, ask_user]`：结论在前，提问在后；`router_stay_silent` 与所有
// 执行/监管动作仍然必须单独。
//
// 模型实际调用顺序常常是「先问再补结论」，归一放在 collector 出口，所以这里的
// 反序输入必须也落成 say 在前。
func TestRouterRouteAllowsSayBeforeAskUser(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls []scriptedRouterCall
	}{
		{"say first", []scriptedRouterCall{
			{tool: "router_message_user", args: map[string]any{"body": "两个方案都可行，但风险不同。"}},
			{tool: "router_ask_user", args: map[string]any{"question": "走哪个？", "options": []any{"A", "B"}}},
		}},
		{"ask first", []scriptedRouterCall{
			{tool: "router_ask_user", args: map[string]any{"question": "走哪个？", "options": []any{"A", "B"}}},
			{tool: "router_message_user", args: map[string]any{"body": "两个方案都可行，但风险不同。"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t, RouterModeRoute)
			f.agent.calls = tc.calls
			ctx := context.Background()

			if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "这个怎么选", CommentWorkflowChoiceEmpty, nil); err != nil {
				t.Fatalf("CreateUserActivity: %v", err)
			}
			decision := f.waitDecision(t, RouterDecisionApplied)
			if decision.AppliedSeq != 2 {
				t.Fatalf("applied_seq = %d, want both actions applied", decision.AppliedSeq)
			}
			if len(decision.Actions) != 2 {
				t.Fatalf("actions = %#v", decision.Actions)
			}
			if decision.Actions[0].Kind != RouterActionSay || decision.Actions[1].Kind != RouterActionAskUser {
				t.Fatalf("action order = %s, %s; want say then ask_user", decision.Actions[0].Kind, decision.Actions[1].Kind)
			}

			// task_activities 退役后：say 正文只落决策动作；提问只落一条
			// Router 提问待办，历史表不再多任何回复行。
			if !strings.Contains(decision.Actions[0].Body, "两个方案都可行") {
				t.Fatalf("say body = %q, want the leading conclusion", decision.Actions[0].Body)
			}
			if decision.Actions[0].Purpose != "chat" {
				t.Fatalf("say purpose = %q, want chat for the leading position", decision.Actions[0].Purpose)
			}
			assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)
			all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
			if err != nil {
				t.Fatalf("ListIncludingHidden: %v", err)
			}
			if got := countActivityType(all, ActivityTypeQuestion); got != 0 {
				t.Fatalf("question activity rows = %d, want 0; ask must live only in pending_asks", got)
			}
			asks, err := openRouterQuestionAsks(t, f, "task-1")
			if err != nil {
				t.Fatalf("open router asks: %v", err)
			}
			if len(asks) != 1 || len(asks[0].Questions) == 0 ||
				!strings.Contains(asks[0].Questions[0].Question, "走哪个？") {
				t.Fatalf("router asks = %+v, want the single ask about 走哪个？", asks)
			}
		})
	}
}

// `router_stay_silent` 与其它动作同轮时是噪声，不是决策：归一必须丢掉它并保留真正的
// 动作。
//
// 现场（2026-11-26 task_d404e3fb7465e26e）：模型把 silent 当作「不要另写回复」的
// 修饰语，和 message_agent / ask_user / say 同轮调用。旧规则整轮 rejected，结果
// 是提问卡与转交一起丢掉 —— 用户侧零可见，只能等下一轮重跑（数分钟）。
func TestNormalizeRouterActionDropsRedundantSilent(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []RouterAction
		want []RouterActionKind
	}{
		{
			name: "message_agent + silent",
			in:   []RouterAction{{Kind: RouterActionMessageAgent}, {Kind: RouterActionSilent}},
			want: []RouterActionKind{RouterActionMessageAgent},
		},
		{
			name: "silent + say",
			in:   []RouterAction{{Kind: RouterActionSilent}, {Kind: RouterActionSay, Body: "结论"}},
			want: []RouterActionKind{RouterActionSay},
		},
		{
			name: "say + silent + ask_user",
			in:   []RouterAction{{Kind: RouterActionSay, Body: "结论"}, {Kind: RouterActionSilent}, {Kind: RouterActionAskUser, Question: "走哪个？"}},
			want: []RouterActionKind{RouterActionSay, RouterActionAskUser},
		},
		{
			name: "ask_user + silent",
			in:   []RouterAction{{Kind: RouterActionAskUser, Question: "走哪个？"}, {Kind: RouterActionSilent}},
			want: []RouterActionKind{RouterActionAskUser},
		},
		{
			name: "silent alone keeps",
			in:   []RouterAction{{Kind: RouterActionSilent, Reason: "没有变化"}},
			want: []RouterActionKind{RouterActionSilent},
		},
		{
			name: "duplicate silent collapses to one",
			in:   []RouterAction{{Kind: RouterActionSilent}, {Kind: RouterActionSilent}},
			want: []RouterActionKind{RouterActionSilent},
		},
		{
			name: "message_agent + silent + silent",
			in:   []RouterAction{{Kind: RouterActionMessageAgent}, {Kind: RouterActionSilent}, {Kind: RouterActionSilent}},
			want: []RouterActionKind{RouterActionMessageAgent},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRouterActionOrder(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("normalized actions = %v, want kinds %v", actionKinds(got), tc.want)
			}
			for index := range got {
				if got[index].Kind != tc.want[index] {
					t.Fatalf("normalized actions = %v, want kinds %v", actionKinds(got), tc.want)
				}
				if got[index].Seq != index {
					t.Fatalf("seq[%d] = %d, want %d (actions=%v)", index, got[index].Seq, index, actionKinds(got))
				}
			}
		})
	}
}

func actionKinds(actions []RouterAction) []RouterActionKind {
	out := make([]RouterActionKind, len(actions))
	for index, action := range actions {
		out[index] = action.Kind
	}
	return out
}

// 开场白必须先于执行/监管动作落库：用户要看到「Router 说明怎么走」再看到派发。
// 模型按工具调用顺序写反（先交付、后解释）时，归一把 say 提到前面；多条 say
// 保持相对顺序。ask_user 仍在最后（它与 say 的先后由上一个测试钉住）。
func TestNormalizeRouterActionPutsSayBeforeExecution(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []RouterAction
		want []RouterActionKind
	}{
		{
			name: "message_agent then say",
			in:   []RouterAction{{Kind: RouterActionMessageAgent, Body: "交给主会话"}, {Kind: RouterActionSay, Body: "收到，目标是 X"}},
			want: []RouterActionKind{RouterActionSay, RouterActionMessageAgent},
		},
		{
			name: "run_workflow then say",
			in:   []RouterAction{{Kind: RouterActionRunWorkflow, WorkflowID: "wf"}, {Kind: RouterActionSay, Body: "用 wf 跑"}},
			want: []RouterActionKind{RouterActionSay, RouterActionRunWorkflow},
		},
		{
			name: "say then execution keeps order",
			in:   []RouterAction{{Kind: RouterActionSay, Body: "收到"}, {Kind: RouterActionRunWorkflow, WorkflowID: "wf"}},
			want: []RouterActionKind{RouterActionSay, RouterActionRunWorkflow},
		},
		{
			name: "two says stay in relative order before execution",
			in: []RouterAction{
				{Kind: RouterActionRunWorkflow, WorkflowID: "wf"},
				{Kind: RouterActionSay, Body: "第一句"},
				{Kind: RouterActionSay, Body: "第二句"},
			},
			want: []RouterActionKind{RouterActionSay, RouterActionSay, RouterActionRunWorkflow},
		},
		{
			name: "say + ask_user + execution keeps ask last",
			in: []RouterAction{
				{Kind: RouterActionAskUser, Question: "走哪个？"},
				{Kind: RouterActionRunWorkflow, WorkflowID: "wf"},
				{Kind: RouterActionSay, Body: "收到"},
			},
			want: []RouterActionKind{RouterActionSay, RouterActionRunWorkflow, RouterActionAskUser},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRouterActionOrder(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("normalized actions = %v, want kinds %v", actionKinds(got), tc.want)
			}
			for index := range got {
				if got[index].Kind != tc.want[index] {
					t.Fatalf("normalized actions = %v, want kinds %v", actionKinds(got), tc.want)
				}
				if got[index].Seq != index {
					t.Fatalf("seq[%d] = %d, want %d (actions=%v)", index, got[index].Seq, index, actionKinds(got))
				}
			}
		})
	}
}
