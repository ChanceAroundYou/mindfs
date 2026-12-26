package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRouterSessionIsolationOnSelectionChange(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	claude := RouterConfig{Agent: "claude", Model: "opus", Effort: "high"}
	codex := RouterConfig{Agent: "codex", Model: "gpt-6.3-astra", Effort: "high"}
	for _, tc := range []struct {
		name         string
		from, to     RouterConfig
		reuse, close bool
	}{
		{"stable Claude", claude, claude, true, false},
		{"model", claude, claude.WithSelection("", "sonnet", "high"), false, true},
		{"effort", claude, claude.WithSelection("", "", "low"), false, true},
		{"Claude to Codex", claude, codex, false, true},
		{"ephemeral Codex", codex, codex, false, false},
		{"Codex to Claude", codex, claude, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &closeCountingRouterAgent{}
			f.router.recordSession(ctx, tc.from, RouterPromptHash(), "task-1", f.rootID,
				RouterAgentResult{SessionKey: "router-task-1"}, RouterSessionActive, "")
			first, last := f.router.routerTurnState(ctx, "task-1", RouterPromptHash(), tc.to)
			if first == tc.reuse || last.IsZero() == tc.reuse {
				t.Errorf("first=%v last=%v, reuse=%v", first, last, tc.reuse)
			}
			key := f.router.prepareSessionKey(ctx, agent, f.rootID, "task-1", tc.to, RouterPromptHash())
			wantKey := ""
			if tc.reuse {
				wantKey = "router-task-1"
			}
			if key != wantKey {
				t.Errorf("session key=%q, want %q", key, wantKey)
			}
			if tc.close {
				if len(agent.closed) != 1 || agent.closed[0] != "router-task-1" {
					t.Errorf("closed=%v, want [router-task-1]", agent.closed)
				}
				// 新回合若打开失败，下一轮切回原配置时也不能把已关的会话当作活跃。
				if first, _ := f.router.routerTurnState(ctx, "task-1", RouterPromptHash(), tc.from); !first {
					t.Error("closed session still marked reusable")
				}
			} else if len(agent.closed) != 0 {
				t.Errorf("unexpected close=%v", agent.closed)
			}
		})
	}
}

func TestEphemeralCodexRouterRepairIncludesOriginalTurn(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	agent := &fakeRouterAgent{}
	f.svc.SetRouterAgent(agent)
	config := RouterConfig{Agent: "codex", Model: "gpt-6.3-astra"}.Normalized()
	brief := &SituationBrief{
		Task:    RouterBriefTask{ID: "task-1", RootID: f.rootID, Name: "隔离验证"},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage, UserMessage: &RouterBriefUserMessage{ID: "codex-repair", Body: "检查构建"}},
	}
	RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{RootID: f.rootID, TaskID: "task-1", MessageID: "codex-repair", RawBody: "检查构建"})
	decision := &RouterDecision{TaskID: "task-1", RootID: f.rootID, RouterSessionKey: "router-task-1"}
	if _, ok := f.router.repairRejectedTurn(context.Background(), config, RouterPromptHash(), brief, decision, errors.New("动作冲突")); !ok {
		t.Fatal("repair did not produce an action")
	}
	req, ok := agent.lastRequest()
	if !ok || req.SessionKey != "" || !strings.Contains(req.Prompt, "动作冲突") || strings.Count(req.Prompt, "检查构建") != 1 ||
		!strings.Contains(req.DeveloperInstructions, RouterDeveloperInstructions()) || !strings.Contains(req.DeveloperInstructions, "隔离验证") {
		t.Fatalf("repair got session=%q prompt=%q, missing standalone repair context", req.SessionKey, req.Prompt)
	}
}

func TestEphemeralCodexRouterRendersFreshContext(t *testing.T) {
	brief := &SituationBrief{
		Task:             RouterBriefTask{ID: "task-fresh", RootID: "root-fresh", Name: "独立回合"},
		Trigger:          RouterBriefTrigger{Kind: RouterTriggerUserMessage, UserMessage: &RouterBriefUserMessage{ID: "codex-fresh", Body: "继续检查"}},
		RecentActivities: []RouterBriefActivity{{ID: "prior", Type: "agent_reply", BodyExcerpt: "已读代码"}},
		Workflows:        []RouterBriefWorkflow{{ID: "wf-check", Name: "核验"}},
	}
	RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{RootID: brief.Task.RootID, TaskID: brief.Task.ID, MessageID: "codex-fresh", RawBody: "继续检查"})
	for i := 0; i < 2; i++ {
		prompt := renderTaskTurnMessage(brief, true, time.Time{}, true)
		content, dev, structured, err := SplitRouterPromptForRuntime(prompt, RouterDeveloperInstructions())
		if err != nil || !structured || content != "继续检查" {
			t.Fatalf("turn %d content=%q structured=%v err=%v", i, content, structured, err)
		}
		for _, want := range []string{"独立回合", "已读代码", "wf-check"} {
			if strings.Count(dev, want) != 1 {
				t.Errorf("turn %d expected %q once in developer context", i, want)
			}
		}
	}
}

func TestRouterConfigWithAgentOverride(t *testing.T) {
	base := RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high"}.Normalized()

	same := base.WithAgentOverride("claude")
	if same.Agent != "claude" || same.Model != "opus" || same.Effort != "high" {
		t.Fatalf("same-agent override = %q/%q/%q, want claude/opus/high", same.Agent, same.Model, same.Effort)
	}
	empty := base.WithAgentOverride("")
	if empty.Agent != "claude" || empty.Model != "opus" || empty.Effort != "high" {
		t.Fatalf("empty override = %q/%q/%q, want claude/opus/high", empty.Agent, empty.Model, empty.Effort)
	}
	other := base.WithAgentOverride("codex")
	if other.Agent != "codex" || other.Model != "" || other.Effort != "" {
		t.Fatalf("cross-agent override = %q/%q/%q, want codex with default model/effort", other.Agent, other.Model, other.Effort)
	}
}

func TestRouterConfigWithModelOverride(t *testing.T) {
	base := RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high"}.Normalized()

	sameAgent := base.WithSelection("claude", "sonnet", "")
	if sameAgent.Agent != "claude" || sameAgent.Model != "sonnet" || sameAgent.Effort != "" {
		t.Fatalf("same-agent model override = %q/%q/%q, want claude/sonnet with default effort", sameAgent.Agent, sameAgent.Model, sameAgent.Effort)
	}
	otherAgent := base.WithSelection("codex", "gpt-5", "")
	if otherAgent.Agent != "codex" || otherAgent.Model != "gpt-5" || otherAgent.Effort != "" {
		t.Fatalf("cross-agent model override = %q/%q/%q, want codex/gpt-5 with default effort", otherAgent.Agent, otherAgent.Model, otherAgent.Effort)
	}
	emptyModel := base.WithSelection("claude", "", "")
	if emptyModel.Agent != "claude" || emptyModel.Model != "opus" || emptyModel.Effort != "high" {
		t.Fatalf("empty model override = %q/%q/%q, want claude/opus/high", emptyModel.Agent, emptyModel.Model, emptyModel.Effort)
	}
	sameAgentEffort := base.WithSelection("claude", "opus", "low")
	if sameAgentEffort.Agent != "claude" || sameAgentEffort.Model != "opus" || sameAgentEffort.Effort != "low" {
		t.Fatalf("same-agent effort override = %q/%q/%q, want claude/opus/low", sameAgentEffort.Agent, sameAgentEffort.Model, sameAgentEffort.Effort)
	}
	explicitEffort := base.WithSelection("claude", "sonnet", "low")
	if explicitEffort.Agent != "claude" || explicitEffort.Model != "sonnet" || explicitEffort.Effort != "low" {
		t.Fatalf("model+effort override = %q/%q/%q, want claude/sonnet/low", explicitEffort.Agent, explicitEffort.Model, explicitEffort.Effort)
	}
}

func TestRouteTurnUsesExplicitModelOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	if _, _, err := f.activity.CreateUserActivityWithSelection(
		context.Background(), "task-1", "同一个 agent 换个模型", CommentWorkflowChoiceEmpty, nil, TurnSelection{Agent: "claude", Model: "sonnet"},
	); err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "sonnet", "")
}

func TestQueuedRouteTurnUsesExplicitModelOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	ctx := context.Background()
	if _, err := f.activity.QueueUserActivityWithSelection(ctx, "task-1", "排队后换模型", CommentWorkflowChoiceEmpty, nil, TurnSelection{Agent: "claude", Model: "sonnet"}); err != nil {
		t.Fatalf("QueueUserActivityWithSelection: %v", err)
	}
	if _, _, err := f.activity.DispatchQueuedUserActivity(ctx, "task-1"); err != nil {
		t.Fatalf("DispatchQueuedUserActivity: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "sonnet", "")
}

func TestRouteTurnUsesExplicitEffortOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	if _, _, err := f.activity.CreateUserActivityWithSelection(
		context.Background(), "task-1", "同一个 agent 换个档位", CommentWorkflowChoiceEmpty, nil, TurnSelection{Agent: "claude", Model: "opus", Effort: "low"},
	); err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "opus", "low")
}

func TestQueuedRouteTurnUsesExplicitEffortOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	ctx := context.Background()
	if _, err := f.activity.QueueUserActivityWithSelection(ctx, "task-1", "排队后换档位", CommentWorkflowChoiceEmpty, nil, TurnSelection{Agent: "claude", Model: "opus", Effort: "low"}); err != nil {
		t.Fatalf("QueueUserActivityWithSelection: %v", err)
	}
	if _, _, err := f.activity.DispatchQueuedUserActivity(ctx, "task-1"); err != nil {
		t.Fatalf("DispatchQueuedUserActivity: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "opus", "low")
}

func TestRouteTurnUsesExplicitAgentOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	if _, _, err := f.activity.CreateUserActivityWithAgent(
		context.Background(), "task-1", "用选中的 agent 调度", CommentWorkflowChoiceEmpty, nil, "codex",
	); err != nil {
		t.Fatalf("CreateUserActivityWithAgent: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "codex", "", "")
}

func TestQueuedRouteTurnUsesExplicitAgentOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	ctx := context.Background()
	if _, err := f.activity.QueueUserActivityWithAgent(ctx, "task-1", "排队后再调度", CommentWorkflowChoiceEmpty, nil, "codex"); err != nil {
		t.Fatalf("QueueUserActivityWithAgent: %v", err)
	}
	if _, _, err := f.activity.DispatchQueuedUserActivity(ctx, "task-1"); err != nil {
		t.Fatalf("DispatchQueuedUserActivity: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "codex", "", "")
}

func TestRouteTurnKeepsRouterConfigWithoutAgentOverride(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "opus", Effort: "high", IdleClose: time.Hour})

	if _, _, err := f.activity.CreateUserActivity(
		context.Background(), "task-1", "按 Router 默认配置调度", CommentWorkflowChoiceEmpty, nil,
	); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "opus", "high")
}

func assertRouterTurnConfig(t *testing.T, agent *scriptedRouterAgent, wantAgent, wantModel, wantEffort string) {
	t.Helper()
	var gotAgent, gotModel, gotEffort string
	waitForCondition(t, func() bool {
		a, m, e, ok := agent.lastTurnConfig()
		if ok {
			gotAgent, gotModel, gotEffort = a, m, e
		}
		return ok
	})
	if gotAgent != wantAgent || gotModel != wantModel || gotEffort != wantEffort {
		t.Fatalf("router turn config = %q/%q/%q, want %q/%q/%q", gotAgent, gotModel, gotEffort, wantAgent, wantModel, wantEffort)
	}
}
