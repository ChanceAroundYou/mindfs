package kanban

import (
	"context"
	"testing"
	"time"
)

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
