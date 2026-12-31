package api

import (
	"context"
	"net/http/httptest"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

// Router 会话转录必须能看到 say 回复（计划 §7.4：task_activities 退役后
// 块流是回复的唯一载体）。回复主要经 router_message_user 工具落进会话：
// 工具调用块 Meta["input"] 带原始参数 JSON，turn 正文要把它还原出来；
// 模型同轮文本与工具正文重复时去重。

func sayToolCallBlock(seq, pos int, callID, body string) session.Block {
	return session.Block{
		Seq:  seq,
		Pos:  pos,
		Type: session.BlockTypeToolCall,
		ToolCall: &agenttypes.ToolCall{
			CallID: callID,
			Title:  "mcp__mindfs_router__router_message_user",
			Status: "completed",
			Kind:   agenttypes.ToolKindOther,
			Meta:   map[string]any{"input": `{"body":"` + body + `","purpose":"chat"}`},
		},
	}
}

// routerTranscriptFixture 建好一个 Router 会话：user 提问 + 空正文的
// assistant 回合（回复只经 say 工具落块流）。返回 app/manager/session/root。
func routerTranscriptFixture(t *testing.T) (*AppContext, *session.Manager, *session.Session, string) {
	t.Helper()
	app, rootID, manager := newWindowTestApp(t)
	ctx := context.Background()
	s, err := manager.Create(ctx, session.CreateInput{Type: session.TypeRouter, Name: "router"})
	if err != nil {
		t.Fatalf("create router session: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, s, "user", "帮我看看这个问题", "claude", "", "", ""); err != nil {
		t.Fatalf("add user exchange: %v", err)
	}
	if err := manager.AddExchangeForAgent(ctx, s, "assistant", "", "claude", "", "", ""); err != nil {
		t.Fatalf("add assistant exchange: %v", err)
	}
	current, err := manager.Get(ctx, s.Key, 0)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	return app, manager, current, rootID
}

func renderRouterTranscript(t *testing.T, app *AppContext, rootID string, s *session.Session) []map[string]any {
	t.Helper()
	uc := &usecase.Service{Registry: app}
	req := httptest.NewRequest("GET", "/api/tasks/t/router-session/transcript", nil)
	return routerTranscriptTurns(req, uc, rootID, s.Key, s.Exchanges)
}

func TestRouterTranscriptShowsSayToolReply(t *testing.T) {
	app, manager, s, rootID := routerTranscriptFixture(t)
	if err := manager.AppendBlocks(context.Background(), s.Key, []session.Block{
		sayToolCallBlock(2, 0, "call-say-1", "我先看一下"),
	}); err != nil {
		t.Fatalf("append blocks: %v", err)
	}
	turns := renderRouterTranscript(t, app, rootID, s)
	if len(turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(turns))
	}
	text, _ := turns[1]["text"].(string)
	if text != "我先看一下" {
		t.Fatalf("assistant turn text = %q, want say tool body", text)
	}
}

func TestRouterTranscriptDedupesTextAndSayToolBody(t *testing.T) {
	app, manager, s, rootID := routerTranscriptFixture(t)
	if err := manager.AppendBlocks(context.Background(), s.Key, []session.Block{
		{Seq: 2, Pos: 0, Type: session.BlockTypeText, Text: "收到，马上处理"},
		sayToolCallBlock(2, 1, "call-say-2", "收到，马上处理"),
	}); err != nil {
		t.Fatalf("append blocks: %v", err)
	}
	turns := renderRouterTranscript(t, app, rootID, s)
	text, _ := turns[1]["text"].(string)
	if text != "收到，马上处理" {
		t.Fatalf("assistant turn text = %q, want deduped single body", text)
	}
}

func TestRouterTranscriptKeepsDistinctSayBodies(t *testing.T) {
	app, manager, s, rootID := routerTranscriptFixture(t)
	if err := manager.AppendBlocks(context.Background(), s.Key, []session.Block{
		sayToolCallBlock(2, 0, "call-say-3", "第一句"),
		sayToolCallBlock(2, 1, "call-say-4", "第二句"),
	}); err != nil {
		t.Fatalf("append blocks: %v", err)
	}
	turns := renderRouterTranscript(t, app, rootID, s)
	text, _ := turns[1]["text"].(string)
	if text != "第一句\n第二句" {
		t.Fatalf("assistant turn text = %q, want both bodies", text)
	}
}

// 代答/交答复的回执行退役后，router_answer_ask 的 body 是对话里唯一的
// 「发生了什么」（#152）；结构化代答（只有 ask_id、无 body）不渲染正文，
// 由待答卡收口状态承载。
func TestRouterTranscriptShowsAnswerToolBody(t *testing.T) {
	app, manager, s, rootID := routerTranscriptFixture(t)
	if err := manager.AppendBlocks(context.Background(), s.Key, []session.Block{
		{Seq: 2, Pos: 0, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{
			CallID: "call-answer-1",
			Title:  "mcp__mindfs_router__router_answer_ask",
			Status: "completed",
			Kind:   agenttypes.ToolKindOther,
			Meta:   map[string]any{"input": `{"body":"已把你的答复交给构建节点，正在带着答复重跑。","node_id":"build"}`},
		}},
		{Seq: 2, Pos: 1, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{
			CallID: "call-answer-2",
			Title:  "router_answer_ask",
			Status: "completed",
			Kind:   agenttypes.ToolKindOther,
			Meta:   map[string]any{"input": `{"ask_id":"ask-c01","answers":{"q_0":"A"}}`},
		}},
	}); err != nil {
		t.Fatalf("append blocks: %v", err)
	}
	turns := renderRouterTranscript(t, app, rootID, s)
	text, _ := turns[1]["text"].(string)
	if text != "已把你的答复交给构建节点，正在带着答复重跑。" {
		t.Fatalf("assistant turn text = %q, want the answer body only (structured answer renders nothing)", text)
	}
}
