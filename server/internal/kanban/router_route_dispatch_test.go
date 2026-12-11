package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRouterRouteSayRepliesWithoutLegacyDispatch(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_say", args: map[string]any{"body": "收到，我先梳理一下"}}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我改登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	if placeholder == nil || placeholder.Status != ActivityStatusPending {
		t.Fatalf("placeholder = %#v, want a pending agent activity", placeholder)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if placeholder.ID != decision.PlaceholderActivityID {
		t.Fatalf("placeholder id = %q, decision placeholder = %q", placeholder.ID, decision.PlaceholderActivityID)
	}
	if decision.Agreement != RouterAgreementNoRouter || decision.LegacyAction != nil {
		t.Fatalf("route decision kept shadow fields: agreement=%q legacy=%#v", decision.Agreement, decision.LegacyAction)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusCompleted || act.Body != "收到，我先梳理一下" {
		t.Fatalf("applied say = status %q body %q", act.Status, act.Body)
	}
	// 回了话就是「等人看」：任务头停在待审核，不能退回未开始（任务 #87）。
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q, want waiting_user after a router say", task.Status)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("route say started legacy runs: %#v", runs)
	}
	select {
	case <-f.direct.done:
		t.Fatal("say must not start a direct agent turn")
	default:
	}
	decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %d err=%v", len(decisions), err)
	}
	if decisions[0].AppliedSeq != 1 {
		t.Fatalf("applied_seq = %d, want 1", decisions[0].AppliedSeq)
	}
}

func TestRouterRouteRunWorkflowStartsRunWithPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_run_workflow",
		args: map[string]any{"workflow_id": "workflow-feature", "reason": "多步骤需求"},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "做一个设置页", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionApplied)
	if len(decision.Actions) != 1 || decision.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("actions = %#v", decision.Actions)
	}
	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if !strings.Contains(runs[0].Version, "workflow-feature") {
		t.Fatalf("run version = %q, want the router-chosen workflow", runs[0].Version)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.RunID != runs[0].ID {
		t.Fatalf("placeholder run id = %q, want %q", act.RunID, runs[0].ID)
	}
	// 运行层真实跑完后占位回复必须是终态，而不是永远 pending。
	if err := f.svc.WaitWorkflowRunIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatalf("WaitWorkflowRunIdle: %v", err)
	}
	waitForCondition(t, func() bool {
		act, err := NewActivityStore(f.store.db).Get(ctx, placeholder.ID)
		return err == nil && act.Status == ActivityStatusCompleted
	})
}

// session_mode：continue 把新一轮 Run 直接绑到任务最近在用的会话；缺省 new
// 留空，由第一个节点惰性建新会话（2026-11-20 用户决策）。
func TestRouterRouteRunWorkflowSessionMode(t *testing.T) {
	cases := []struct {
		name        string
		args        map[string]any
		wantMain    bool
		description string
	}{
		{
			name:        "continue binds the latest task session",
			args:        map[string]any{"workflow_id": "workflow-feature", "session_mode": "continue"},
			wantMain:    true,
			description: "continue 必须接续任务主会话",
		},
		{
			name:        "default starts a new session",
			args:        map[string]any{"workflow_id": "workflow-feature"},
			wantMain:    false,
			description: "默认 new 不能落在任务主会话里",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t, RouterModeRoute)
			ctx := context.Background()
			if err := f.svc.SetTaskMainSessionKey(ctx, f.rootID, "task-1", "sess-main"); err != nil {
				t.Fatalf("SetTaskMainSessionKey: %v", err)
			}
			f.agent.calls = []scriptedRouterCall{{tool: "router_run_workflow", args: tc.args}}
			if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "接着上一轮做", CommentWorkflowChoiceEmpty, nil); err != nil {
				t.Fatalf("CreateUserActivity: %v", err)
			}
			f.waitDecision(t, RouterDecisionApplied)
			runs := f.runs(t)
			if len(runs) != 1 {
				t.Fatalf("runs = %d, want 1", len(runs))
			}
			// new 的会话是第一个节点惰性建的，这里只钉「不接续主会话」这条
			// 用户可见契约；建会话/写回 Run 由 prepare 层的用例覆盖。
			got := runs[0].SessionKey
			if tc.wantMain && got != "sess-main" {
				t.Fatalf("run session = %q, want sess-main (%s)", got, tc.description)
			}
			if !tc.wantMain && got == "sess-main" {
				t.Fatalf("run session = %q, must not reuse the task main session (%s)", got, tc.description)
			}
		})
	}
}

func TestRouterRouteMessageAgentUsesRouterBody(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_message_agent",
		args: map[string]any{"body": "检查登录接口的超时配置", "reason": "直接改代码"},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "登录有问题", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	select {
	case <-f.direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct executor was not started by message_agent")
	}
	if f.direct.got != "检查登录接口的超时配置" {
		t.Fatalf("direct body = %q, want the router's body", f.direct.got)
	}
	waitForCondition(t, func() bool {
		act, err := NewActivityStore(f.store.db).Get(ctx, placeholder.ID)
		return err == nil && act.Status == ActivityStatusCompleted && act.Body == "" &&
			strings.Contains(act.Summary, "转述摘要尚未生成")
	})
	stored := f.reloadActivity(t, placeholder.ID)
	if strings.Contains(stored.Summary, "agent 直连回复") {
		t.Fatalf("summary = %q, direct reply must stay in the transcript", stored.Summary)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("message_agent must not create a run: %#v", runs)
	}
}

func TestRouterRouteAskUserWaitsForReply(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "要改哪个登录入口？", "options": []any{"Web", "App"}},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "改登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusWaitingUser || !strings.Contains(act.Body, "要改哪个登录入口") {
		t.Fatalf("ask_user activity = status %q body %q", act.Status, act.Body)
	}
}

func TestRouterRouteSilentHidesPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_silent", args: map[string]any{"reason": "无需回复"}}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "（补充）", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	visible, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, act := range visible {
		if act.ID == placeholder.ID {
			t.Fatalf("silent placeholder is still visible: %#v", act)
		}
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	found := false
	for _, act := range all {
		if act.ID == placeholder.ID && act.Hidden {
			found = true
		}
	}
	if !found {
		t.Fatal("silent placeholder must stay as a hidden audit row")
	}
}

func TestRouterRouteAgentFailureDoesNotDispatchAlternativeWorkflow(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.err = errors.New("router cli crashed")
	ctx := context.Background()

	userAct, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFailed)
	if !strings.Contains(decision.Error, "router cli crashed") {
		t.Fatalf("failure error = %q", decision.Error)
	}
	assertNoAlternativeWorkflow(t, f)
	// 原留言必须还在；占位要收口成失败态，不能永远 pending，也不能被隐藏。
	assertUserMessageVisible(t, f, ctx, userAct.ID, "修复登录")
	assertPlaceholderFailed(t, f, placeholder.ID)
	f.waitNoDispatchNotice(t, ctx, decision.ID)
}

// TestRouterRouteEmptyFinalTextFallsBackInsteadOfSilent 的名字保留历史，语义已
// 收紧：空回合不是「故意沉默」，但它也不再回落旧路径 —— 而是 failed + 可见
// 失败原因，原留言保留、占位收口、绝不启动 recommender 选出的 workflow。
func TestRouterRouteEmptyFinalTextFallsBackInsteadOfSilent(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.final = "   " // 无工具调用、空最终文本
	ctx := context.Background()

	userAct, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我看看这个报错", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFailed)
	if !strings.Contains(decision.Error, "no decision") {
		t.Fatalf("failure error = %q, want an explicit empty-decision failure", decision.Error)
	}
	assertNoAlternativeWorkflow(t, f)
	assertUserMessageVisible(t, f, ctx, userAct.ID, "帮我看看这个报错")
	assertPlaceholderFailed(t, f, placeholder.ID)
	f.waitNoDispatchNotice(t, ctx, decision.ID)
}

func TestRouterRouteInvalidActionsRejectWithoutAlternativeWorkflow(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_agent", args: map[string]any{"body": "直连"}},
		{tool: "router_run_workflow", args: map[string]any{"workflow_id": "workflow-debug"}},
	}
	ctx := context.Background()

	userAct, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionRejected)
	if !strings.Contains(decision.Error, "at most one execution") {
		t.Fatalf("rejected error = %q", decision.Error)
	}
	assertNoAlternativeWorkflow(t, f)
	assertUserMessageVisible(t, f, ctx, userAct.ID, "修复登录")
	assertPlaceholderFailed(t, f, placeholder.ID)
	f.waitRejectedNotice(t, ctx, decision.ID, "没有改用其他 workflow")
}

// TestRouterRouteRejectedTurnSalvagesSayIntoPlaceholder 保留被拒回合的纯文本：
// 用户已经看到「正在想」的占位必须被模型结论原地填上，而不是再起一条重复回复；
// 同时有副作用的动作一个都不执行，也不改派 workflow。
func TestRouterRouteRejectedTurnSalvagesSayIntoPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_say", args: map[string]any{"body": "结论：先修登录态"}},
		{tool: "router_message_agent", args: map[string]any{"body": "直连"}},
		{tool: "router_run_workflow", args: map[string]any{"workflow_id": "workflow-debug"}},
	}
	ctx := context.Background()

	userAct, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionRejected)
	if !strings.Contains(decision.Error, "at most one execution") {
		t.Fatalf("rejected error = %q", decision.Error)
	}
	assertNoAlternativeWorkflow(t, f)
	assertUserMessageVisible(t, f, ctx, userAct.ID, "修复登录")
	var act *TaskActivity
	waitForCondition(t, func() bool {
		act = f.reloadActivity(t, placeholder.ID)
		return act.Status == ActivityStatusCompleted && act.Body == "结论：先修登录态"
	})
	if act.Hidden {
		t.Fatalf("salvaged say must stay visible: %#v", act)
	}
	if act.RunID != "" {
		t.Fatalf("salvaged say must not bind a run: %#v", act)
	}
	f.waitRejectedNotice(t, ctx, decision.ID, "结论单独保留")
}

func assertNoAlternativeWorkflow(t *testing.T, f *routeFixture) {
	t.Helper()
	// 失败路径必须同步收口，不留异步旧路径；给一个短窗口兜住可能的误派发。
	time.Sleep(100 * time.Millisecond)
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("fallback started %d workflow run(s); want none", len(runs))
	}
}

func assertUserMessageVisible(t *testing.T, f *routeFixture, ctx context.Context, id, body string) {
	t.Helper()
	act, err := NewActivityStore(f.store.db).Get(ctx, id)
	if err != nil {
		t.Fatalf("original user message missing: %v", err)
	}
	if act.Body != body {
		t.Fatalf("original user message body = %q, want %q", act.Body, body)
	}
	if act.Hidden {
		t.Fatalf("original user message must stay visible: %#v", act)
	}
}

func assertPlaceholderFailed(t *testing.T, f *routeFixture, id string) {
	t.Helper()
	var act *TaskActivity
	waitForCondition(t, func() bool {
		act = f.reloadActivity(t, id)
		return act.Status == ActivityStatusFailed
	})
	if !strings.Contains(act.Summary, "没有启动") && !strings.Contains(act.Summary, "workflow") {
		t.Fatalf("failed placeholder summary = %q, want a no-workflow reason", act.Summary)
	}
	if act.Hidden {
		t.Fatalf("failed placeholder must stay visible: %#v", act)
	}
}

func (f *routeFixture) waitNoDispatchNotice(t *testing.T, ctx context.Context, decisionID string) *TaskActivity {
	t.Helper()
	var notice *TaskActivity
	waitForCondition(t, func() bool {
		all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
		if err != nil {
			t.Fatalf("ListIncludingHidden: %v", err)
		}
		for _, act := range all {
			if act.ID == "router-turn-not-run:"+decisionID {
				notice = act
				return true
			}
		}
		return false
	})
	if !strings.Contains(notice.Body, "没有启动任何 workflow") {
		t.Fatalf("no-dispatch notice body = %q", notice.Body)
	}
	return notice
}

func (f *routeFixture) waitRejectedNotice(t *testing.T, ctx context.Context, decisionID, want string) *TaskActivity {
	t.Helper()
	var notice *TaskActivity
	waitForCondition(t, func() bool {
		all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
		if err != nil {
			t.Fatalf("ListIncludingHidden: %v", err)
		}
		for _, act := range all {
			if strings.HasPrefix(act.ID, "route-rejected:"+decisionID+":") {
				notice = act
				return true
			}
		}
		return false
	})
	if !strings.Contains(notice.Body, want) {
		t.Fatalf("rejected notice body = %q, want %q", notice.Body, want)
	}
	return notice
}

func TestRouterRouteKeepsExplicitWorkflowChoiceOnLegacyPath(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_say", args: map[string]any{"body": "不应该出现"}}}
	ctx := context.Background()

	listed, err := f.workflows.ListVersions(ctx)
	if err != nil || len(listed) == 0 {
		t.Fatalf("ListVersions: %v", err)
	}
	explicit := ""
	for _, v := range listed {
		if strings.Contains(v.Version, "workflow-debug") {
			explicit = v.Version
			break
		}
	}
	if explicit == "" {
		t.Fatal("no published workflow-debug version")
	}
	if _, agentAct, err := f.activity.CreateUserActivity(ctx, "task-1", "跑调试流程", CommentWorkflowChoiceSpecified, &explicit); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	} else if agentAct == nil || agentAct.RunID == "" {
		t.Fatalf("explicit choice did not take the legacy path: %#v", agentAct)
	}
	time.Sleep(100 * time.Millisecond)
	decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
	if err != nil || len(decisions) != 0 {
		t.Fatalf("explicit choice reached the router: %d decisions err=%v", len(decisions), err)
	}
}
