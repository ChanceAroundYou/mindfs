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
	f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "收到，我先梳理一下"}}}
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
	// task_activities 退役后：say 的正文落在决策动作里，不再回填占位行。
	actions := sayActionsOf(decision)
	if len(actions) != 1 || actions[0].Body != "收到，我先梳理一下" {
		t.Fatalf("decision says = %+v, want the say body", actions)
	}
	assertNoDecisionReplyRows(t, f.store, "task-1", decision.ID)
	// 回了话就是「等人看」：任务头停在待审核，不能退回未开始（任务 #87）。
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user after a router say", task.Status)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("route say started legacy runs: %#v", runs)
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
		tool: "router_start_runflow",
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
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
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
			f.agent.calls = []scriptedRouterCall{{tool: "router_start_runflow", args: tc.args}}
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
		tool: "router_start_runflow",
		args: map[string]any{"body": "检查登录接口的超时配置", "reason": "直接改代码"},
	}}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "登录有问题", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].WorkflowID != WorkflowBuiltInID {
		t.Fatalf("message_agent must land one built-in runflow, got %d runs", len(runs))
	}
	if got := runs[0].Graph.Nodes[0].Params["prompt"]; got != "检查登录接口的超时配置" {
		t.Fatalf("node prompt = %v, want the router's body", got)
	}
	if placeholder.ID == "" {
		t.Fatal("placeholder missing")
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
	// 提问只落一条 Router 提问待办；占位不再变成等待中的卡，而是收进隐藏。
	act := f.reloadActivity(t, placeholder.ID)
	if !act.Hidden {
		t.Fatalf("ask_user placeholder must be hidden, got %+v", act)
	}
	asks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(asks) != 1 || len(asks[0].Questions) == 0 ||
		!strings.Contains(asks[0].Questions[0].Question, "要改哪个登录入口") {
		t.Fatalf("router asks = %+v, want the single ask about 要改哪个登录入口", asks)
	}
}

func TestRouterRouteSilentHidesPlaceholder(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_stay_silent", args: map[string]any{"reason": "无需回复"}}}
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

func TestRouterRouteAgentFailureFailsVisibleAndRecoverable(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.err = errors.New("router cli crashed")
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFailed)
	if !strings.Contains(decision.Error, "router cli crashed") {
		t.Fatalf("decision error = %q, want model failure cause", decision.Error)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("router failure fell back to Worker: %#v", runs)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusFailed || act.Hidden ||
		!strings.Contains(act.Summary, "router cli crashed") {
		t.Fatalf("placeholder = status %q hidden %v summary %q, want visible failure", act.Status, act.Hidden, act.Summary)
	}
	notice := waitRouterFailureNotice(t, f, ctx)
	if notice.ID != "router-turn-failed:"+decision.ID {
		t.Fatalf("notice id = %q, want %q", notice.ID, "router-turn-failed:"+decision.ID)
	}
	if notice.Type != ActivityTypeAttention || notice.Role != "system" {
		t.Fatalf("notice = type %q role %q, want system attention row", notice.Type, notice.Role)
	}
	if !strings.Contains(notice.Body, "没有自动改走 Worker") {
		t.Fatalf("notice body = %q, want explicit no-Worker-fallback message", notice.Body)
	}

	// 失败可恢复：模型恢复后重新留言正常完成，且原失败气泡保持失败。
	f.agent.mu.Lock()
	f.agent.err = nil
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_message_user",
		args: map[string]any{"body": "恢复后回复"},
	}}
	f.agent.mu.Unlock()
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "再试一次", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("second CreateUserActivity: %v", err)
	}
	var second *RouterDecision
	waitForCondition(t, func() bool {
		decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
		if err != nil || len(decisions) < 2 {
			return false
		}
		second = decisions[0]
		return second.Status == RouterDecisionApplied
	})
	// 恢复回合的回复正文落在决策动作里（task_activities 退役后不再回填占位行）。
	actions := sayActionsOf(second)
	if len(actions) != 1 || actions[0].Body != "恢复后回复" {
		t.Fatalf("recovery decision says = %+v, want the recovery reply", actions)
	}
	assertNoDecisionReplyRows(t, f.store, "task-1", second.ID)
	if still := f.reloadActivity(t, placeholder.ID); still.Status != ActivityStatusFailed {
		t.Fatalf("first placeholder changed to %q after recovery", still.Status)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("recovered turn fell back to Worker: %#v", runs)
	}
}

// TestRouterRouteEmptyFinalTextFailsVisibly pins S4 replacement of the old
// silent replay: an empty model final is a visible failed turn with a system
// notice, never a hidden placeholder and never an automatic Worker run.
func TestRouterRouteEmptyFinalTextFailsVisibly(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.final = "   " // 无工具调用、空最终文本
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "帮我看看这个报错", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionFailed)
	if !strings.Contains(decision.Error, "no decision") {
		t.Fatalf("decision error = %q, want explicit empty-decision failure", decision.Error)
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusFailed || act.Hidden ||
		!strings.Contains(act.Summary, "no decision") {
		t.Fatalf("placeholder = status %q hidden %v summary %q, want visible failure", act.Status, act.Hidden, act.Summary)
	}
	notice := waitRouterFailureNotice(t, f, ctx)
	if notice.Type != ActivityTypeAttention || notice.Role != "system" {
		t.Fatalf("notice = type %q role %q, want system attention row", notice.Type, notice.Role)
	}
	for _, want := range []string{"no decision", "没有自动改走 Worker"} {
		if !strings.Contains(notice.Body, want) {
			t.Fatalf("notice body = %q, missing %q", notice.Body, want)
		}
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("empty final fell back to Worker: %#v", runs)
	}
}

// 动作互斥已按 2026-12-17 裁决移除（message_agent + run_workflow 同轮合法），
// 这里改用仍然成立的校验层拒绝：动作总字节超出 MaxBytes（数据完整性边界）。
func TestRouterRouteInvalidActionsRejectWithoutFallback(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour, MaxBytes: 50})
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_start_runflow", args: map[string]any{"body": "把这条主线交给节点执行，不要回落旧路径"}},
		{tool: "router_start_runflow", args: map[string]any{"workflow_id": "workflow-debug"}},
	}
	ctx := context.Background()

	_, placeholder, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	decision := f.waitDecision(t, RouterDecisionRejected)
	if !strings.Contains(decision.Error, "actions exceed") {
		t.Fatalf("rejected error = %q", decision.Error)
	}
	// 被拒回合不能再按留言文本让 recommender 挑一张已发布 workflow 静默起跑。
	time.Sleep(100 * time.Millisecond)
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("rejected turn must not fall back to a run: %#v", runs)
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	var notice *TaskActivity
	for i := range all {
		if strings.HasPrefix(all[i].ID, "route-rejected:") {
			notice = all[i]
		}
	}
	if notice == nil {
		t.Fatal("rejected user turn must leave a visible route-rejected notice")
	}
	act := f.reloadActivity(t, placeholder.ID)
	if act.Status != ActivityStatusFailed {
		t.Fatalf("placeholder status = %q, want failed", act.Status)
	}
	if !strings.Contains(act.Summary, "未执行") {
		t.Fatalf("placeholder summary = %q, want the rejection reason", act.Summary)
	}
}

func TestRouterRouteCarriesExplicitWorkflowChoice(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "收到指定版本"}}}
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
	} else if agentAct == nil || agentAct.RunID != "" {
		t.Fatalf("explicit choice took the legacy path: %#v", agentAct)
	}
	f.waitDecision(t, RouterDecisionApplied)
	if prompt, ok := f.agent.lastPrompt(); !ok || !strings.Contains(prompt, explicit) {
		t.Fatal("specified workflow version missing from Router input")
	}
	if pending, err := f.store.MessageQueue().ListPending(ctx, "task-1"); err != nil || len(pending) != 0 {
		t.Fatalf("pending after decision: %v %v", pending, err)
	}
}
