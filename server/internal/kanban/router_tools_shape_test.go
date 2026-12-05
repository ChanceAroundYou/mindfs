package kanban

import (
	"strings"
	"testing"
)

// 工具调用时就拦住 ask_user 与其他动作的组合，而不是等回合结束整轮 rejected。
// 12-05 #158：ask_user + message_agent / run_workflow 连续两轮被拒，用户只看到
// say 文本，执行动作全部丢失。工具层报错让模型在同一回合内改口。
func TestRouterCollectorRejectsAskUserWithExecution(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 6})
	if _, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "选哪个？"}); err != nil {
		t.Fatalf("record ask_user: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "继续做"})
	if err == nil || !strings.Contains(err.Error(), "ask_user can only be combined with one say") {
		t.Fatalf("message_agent after ask_user must be rejected at tool time, got %v", err)
	}
	if got := len(collector.snapshot()); got != 1 {
		t.Fatalf("rejected action must not be recorded, snapshot len = %d", got)
	}
}

func TestRouterCollectorRejectsAskUserAfterExecution(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 6})
	if _, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "继续做"}); err != nil {
		t.Fatalf("record message_agent: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "选哪个？"})
	if err == nil || !strings.Contains(err.Error(), "ask_user can only be combined with one say") {
		t.Fatalf("ask_user after execution must be rejected at tool time, got %v", err)
	}
}

func TestRouterCollectorRejectsSecondAskUser(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 6})
	if _, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "第一个？"}); err != nil {
		t.Fatalf("record first ask_user: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "第二个？"})
	if err == nil || !strings.Contains(err.Error(), "ask_user must appear once per turn") {
		t.Fatalf("second ask_user must be rejected, got %v", err)
	}
}

func TestRouterCollectorRejectsSecondSayWithAskUser(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 6, MaxSay: 3})
	if _, err := collector.record(RouterAction{Kind: RouterActionSay, Body: "结论"}); err != nil {
		t.Fatalf("record say: %v", err)
	}
	if _, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "选哪个？"}); err != nil {
		t.Fatalf("record ask_user: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionSay, Body: "再补一句"})
	if err == nil || !strings.Contains(err.Error(), "ask_user can only be combined with one say") {
		t.Fatalf("second say with ask_user must be rejected, got %v", err)
	}
}

func TestRouterMaxActionsErrorNamesPerTurn(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 1})
	if _, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "第一件"}); err != nil {
		t.Fatalf("record first action: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "第二件"})
	if err == nil || !strings.Contains(err.Error(), "本回合") || !strings.Contains(err.Error(), "下一回合") {
		t.Fatalf("max-actions error must say it is a per-turn budget, got %v", err)
	}
}
