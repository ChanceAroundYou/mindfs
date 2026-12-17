package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 批次 2（三档进度读）：Router 判「worker 做了什么」不能只看最终 text 回复。
// 没有最终回复时必须扫到最近工具调用——名称、路径、状态——Router 才能说清
// worker 正在做什么、卡在哪一步，而不是误判「什么都没做」后重复派发。

type fakeToolCallReader struct {
	calls map[string][]RouterToolCallBlock
}

func (f *fakeToolCallReader) ReadCompletedToolCalls(_ context.Context, _, sessionKey string) ([]RouterToolCallBlock, error) {
	return f.calls[sessionKey], nil
}

type readProgress struct {
	ToolCalls   int      `json:"tool_calls"`
	Calls       []string `json:"calls,omitempty"`
	LatestTitle string   `json:"latest_title,omitempty"`
}

type readProgressPayload struct {
	TextBlocks int `json:"text_blocks"`
	Blocks     []struct {
		Text string `json:"text"`
	} `json:"blocks"`
	Progress readProgress `json:"progress"`
}

func callReadSessionWithProgress(t *testing.T, env *routerToolEnv, args map[string]any) (readProgressPayload, error) {
	t.Helper()
	var spec *RouterToolSpec
	for _, candidate := range env.tools() {
		if candidate.Name == "router_read_node_session" {
			spec = &candidate
		}
	}
	if spec == nil {
		t.Fatal("router_read_node_session is not exposed")
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	out, err := spec.Handler(context.Background(), raw)
	if err != nil {
		return readProgressPayload{}, err
	}
	var payload readProgressPayload
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal payload %q: %v", out, err)
	}
	return payload, nil
}

// readSessionProgressEnv 在既有夹具上补一个工具调用读取端口。
func readSessionProgressEnv(t *testing.T, calls []RouterToolCallBlock) *routerToolEnv {
	t.Helper()
	_, env, _ := readSessionEnv(t)
	env.toolReplay = &fakeToolCallReader{calls: map[string][]RouterToolCallBlock{"sess-node": calls}}
	return env
}

// TestRouterReadSessionNoTextFallsBackToRecentCalls 是本批核心行为：
// 会话里没有任何最终 text 回复时，Router 仍能看到 worker 最近做了哪些工具调用。
func TestRouterReadSessionNoTextFallsBackToRecentCalls(t *testing.T) {
	env := readSessionProgressEnv(t, []RouterToolCallBlock{
		{CallID: "c1", Title: "Bash", Status: "complete", Kind: "execute"},
		{CallID: "c2", Title: "Edit", Status: "running", Kind: "edit", Paths: []string{"server/internal/kanban/router_read_node_session.go"}},
	})
	env.transcripts = &fakeTranscriptReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-node": {
			{Type: "toolcall", Text: "Bash(git status)"},
			{Type: "reasoning", Text: "内部推理不该进上下文"},
		},
	}}

	payload, err := callReadSessionWithProgress(t, env, map[string]any{})
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if payload.TextBlocks != 0 {
		t.Fatalf("text_blocks = %d, want 0（本例只有工具与推理块）", payload.TextBlocks)
	}
	if len(payload.Progress.Calls) == 0 {
		t.Fatalf("无最终回复时 progress.calls 必须带最近工具调用摘要，got %+v", payload.Progress)
	}
	latest := payload.Progress.Calls[len(payload.Progress.Calls)-1]
	if !strings.Contains(latest, "Edit") || !strings.Contains(latest, "running") {
		t.Fatalf("最近调用摘要应含工具名与状态，got %q", latest)
	}
	if !strings.Contains(latest, "router_read_node_session.go") {
		t.Fatalf("最近调用摘要应含文件路径，got %q", latest)
	}
	if payload.Progress.LatestTitle != "Edit" {
		t.Fatalf("latest_title=%q, want Edit", payload.Progress.LatestTitle)
	}
	// thinking 正文绝不进返回。
	for _, b := range payload.Blocks {
		if strings.Contains(b.Text, "内部推理") {
			t.Fatalf("thinking 正文不得进入返回，got %q", b.Text)
		}
	}
}

// TestRouterReadSessionWithTextKeepsProgressCalls：已有最终回复时，
// 最近工具调用仍应附带——Router 判断「做完没有」要同时看结果与动作。
func TestRouterReadSessionWithTextKeepsProgressCalls(t *testing.T) {
	env := readSessionProgressEnv(t, []RouterToolCallBlock{
		{CallID: "c1", Title: "Bash", Status: "complete", Kind: "execute"},
	})

	payload, err := callReadSessionWithProgress(t, env, map[string]any{})
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if payload.TextBlocks != 2 {
		t.Fatalf("text_blocks = %d, want 2（夹具有两段文本）", payload.TextBlocks)
	}
	if len(payload.Progress.Calls) == 0 {
		t.Fatalf("有最终回复时仍应带最近工具调用，got %+v", payload.Progress)
	}
}

// TestRouterReadSessionEmptyProgressNoFakeCalls：无 text、无工具调用时
// calls 必须为空——Router 此时才可以说「没动静」，且不能编造动作。
func TestRouterReadSessionEmptyProgressNoFakeCalls(t *testing.T) {
	env := readSessionProgressEnv(t, nil)
	env.transcripts = &fakeTranscriptReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-node": {{Type: "reasoning", Text: "只在想"}},
	}}

	payload, err := callReadSessionWithProgress(t, env, map[string]any{})
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	if payload.TextBlocks != 0 || len(payload.Progress.Calls) != 0 {
		t.Fatalf("无 text 无工具调用时应诚实为空，got %+v", payload)
	}
}
