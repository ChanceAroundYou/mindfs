package kanban

import (
	"strings"
	"testing"
)

// 工具调用时就拦住 ask_user 与其他动作的组合，而不是等回合结束整轮 rejected。
// 12-05 #158：ask_user + message_agent / run_workflow 连续两轮被拒，用户只看到
// say 文本，执行动作全部丢失。工具层报错让模型在同一回合内改口。
func TestRouterCollectorRejectsAskUserWithExecution(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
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
	collector := newRouterTurnCollector(RouterConfig{})
	if _, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "继续做"}); err != nil {
		t.Fatalf("record message_agent: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "选哪个？"})
	if err == nil || !strings.Contains(err.Error(), "ask_user can only be combined with one say") {
		t.Fatalf("ask_user after execution must be rejected at tool time, got %v", err)
	}
}

func TestRouterCollectorRejectsSecondAskUser(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
	if _, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "第一个？"}); err != nil {
		t.Fatalf("record first ask_user: %v", err)
	}
	_, err := collector.record(RouterAction{Kind: RouterActionAskUser, Question: "第二个？"})
	if err == nil || !strings.Contains(err.Error(), "ask_user must appear once per turn") {
		t.Fatalf("second ask_user must be rejected, got %v", err)
	}
}

func TestRouterCollectorRejectsSecondSayWithAskUser(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxSay: 3})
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

// 动作计数上限已按 2026-12-17 裁决移除（spec：不用动作次数限制 Router 的流程
// 选择）；同一回合里多条 message_agent 照常记录，不再有「本回合/下一回合」预算话术。
func TestRouterCollectorAllowsManyActionsPerTurn(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{MaxActions: 1})
	if _, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "第一件"}); err != nil {
		t.Fatalf("record first action: %v", err)
	}
	second, err := collector.record(RouterAction{Kind: RouterActionMessageAgent, Body: "第二件"})
	if err != nil {
		t.Fatalf("second action must be recorded, got %v", err)
	}
	if second.Seq != 1 {
		t.Fatalf("second action seq = %d, want 1", second.Seq)
	}
	if got := len(collector.snapshot()); got != 2 {
		t.Fatalf("snapshot len = %d, want 2", got)
	}
}
