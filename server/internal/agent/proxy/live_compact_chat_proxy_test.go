package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// testConversationID is the ACP session id the fake gateway repeats in the
// system prompt, the same shape `agy acp` emits.
const testConversationID = "7d276f37-859b-48e2-a6a4-cb666f543587"

// waitLedgerRequests 等待 chat ledger 的异步结算行出现。
//
// 代理把上游响应完整转发给客户端之后才写 ledger（诊断数据不能挡住这一轮）；
// 客户端读到 EOF 可能早于 handler 写完。全量 go test ./... 并行跑包时机器
// 负载会放大这个窗口，所以断言正数时必须轮询，不能立刻读取。
func waitLedgerRequests(t *testing.T, s *Server, key string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if got := s.SessionContextSaving(key); got.Requests >= want {
			return
		}
		if time.Now().After(deadline) {
			got := s.SessionContextSaving(key)
			t.Fatalf("ledger %s requests = %d, want %d", key, got.Requests, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// chatFoldBody builds a Chat Completions history with `rounds` answered tool
// calls, each carrying a result of `size` bytes in its `output` field.
func chatFoldBody(t *testing.T, rounds, size int) []byte {
	t.Helper()
	messages := []any{
		map[string]any{"role": "system", "content": []any{map[string]any{"text": "identity\nConversation ID: " + testConversationID}}},
		map[string]any{"role": "user", "content": "read the files"},
	}
	for i := 0; i < rounds; i++ {
		callID := fmt.Sprintf("call_%d", i)
		messages = append(messages,
			map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      "read_file",
						"arguments": `{"Path":"/tmp/a.txt"}`,
					},
				}},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      fmt.Sprintf(`{"output":%q}`, strings.Repeat("a", size)),
			},
		)
	}
	body, err := json.Marshal(map[string]any{
		"model":                 "gemini-3.1-pro-preview",
		"max_completion_tokens": 65535,
		"stream":                true,
		"messages":              messages,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func postChat(t *testing.T, s *Server, token string, body []byte) ([]byte, int) {
	t.Helper()
	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":50}}}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	s.RegisterSessionWithHarness(token, upstream.URL, "antigravity-session", harnessAntigravity, true)
	s.RegisterConversation(token, testConversationID, "antigravity-session", true)

	resp, err := http.Post(
		fmt.Sprintf("http://127.0.0.1:%d/p/%s/v1/chat/completions", s.Port(), token),
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return captured, resp.StatusCode
}

func TestChatProxyFoldsAnsweredToolResults(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	body := chatFoldBody(t, 4, 8001)
	forwarded, status := postChat(t, s, "chatfold1", body)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if bytes.Equal(forwarded, body) {
		t.Fatal("chat body was not rewritten")
	}
	if !bytes.Contains(forwarded, []byte("[MindFS live-compact]")) {
		t.Fatal("forwarded chat body has no fold pointer")
	}
	if !bytes.Contains(forwarded, []byte(strings.Repeat("a", 8001))) {
		t.Fatal("the kept round was folded or truncated")
	}
	if !json.Valid(forwarded) {
		t.Fatal("forwarded body is not valid JSON")
	}

	// The chat ledger is written after the response usage arrives, so the
	// context-saving chip has a row without an observation worker.
	waitLedgerRequests(t, s, "antigravity-session", 1)
	saving := s.SessionContextSaving("antigravity-session")
	if saving.Requests != 1 {
		t.Fatalf("ledger requests = %d, want 1", saving.Requests)
	}
	if saving.TotalSavedBytes <= 0 {
		t.Fatalf("ledger saved bytes = %d", saving.TotalSavedBytes)
	}
	if saving.Latest.UsageInput != 50 || saving.Latest.UsageCacheRead != 50 {
		t.Fatalf("usage input/cache = %d/%d, want 50/50", saving.Latest.UsageInput, saving.Latest.UsageCacheRead)
	}
}

func TestChatProxyLeavesModelsPathAlone(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir(), MinBodyBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":[]}`)
	}))
	defer upstream.Close()
	s.RegisterSessionWithHarness("chatmodels1", upstream.URL, "antigravity-session", harnessAntigravity, true)

	body := []byte(`{"nonsense":"` + strings.Repeat("a", 9000) + `"}`)
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/p/chatmodels1/v1/models", s.Port()), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if !bytes.Equal(captured, body) {
		t.Fatal("a non-chat path was rewritten")
	}
}

// TestChatProxyRoutesFoldingPerConversation pins the shared-process fix: one
// `agy acp` process means one proxy token, and two conversations behind that
// token must fold independently instead of one of them pausing the other.
func TestChatProxyRoutesFoldingPerConversation(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var mu sync.Mutex
	var captured [][]byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":50}}}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	const token = "sharedprocess"
	const convA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const convB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	s.RegisterSessionWithHarness(token, upstream.URL, "antigravity-a", harnessAntigravity, true)
	if !s.RegisterConversation(token, convA, "antigravity-a", true) {
		t.Fatal("conversation A must register on a known token")
	}
	if !s.RegisterConversation(token, convB, "antigravity-b", true) {
		t.Fatal("conversation B must register on the same token")
	}

	post := func(body []byte) {
		t.Helper()
		resp, err := http.Post(
			fmt.Sprintf("http://127.0.0.1:%d/p/%s/v1/chat/completions", s.Port(), token),
			"application/json",
			bytes.NewReader(body),
		)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	bodyA := bytes.ReplaceAll(chatFoldBody(t, 4, 8001), []byte(testConversationID), []byte(convA))
	bodyB := bytes.ReplaceAll(chatFoldBody(t, 4, 8001), []byte(testConversationID), []byte(convB))
	post(bodyA)
	post(bodyB)

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("upstream requests = %d, want 2", len(captured))
	}
	if !bytes.Contains(captured[0], []byte("[MindFS live-compact]")) {
		t.Fatal("conversation A was not folded")
	}
	if !bytes.Contains(captured[1], []byte("[MindFS live-compact]")) {
		t.Fatal("conversation B was not folded")
	}
	for key, want := range map[string]int{"antigravity-a": 1, "antigravity-b": 1} {
		waitLedgerRequests(t, s, key, want)
	}
}

// TestChatProxyForwardsUnregisteredConversationUnfolded pins the fail-closed
// path: traffic whose conversation the pool never registered has no owner to
// attribute commits or usage to, so it must pass through untouched. Title
// generation carries no conversation id and is expected here.
func TestChatProxyForwardsUnregisteredConversationUnfolded(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2}}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	s.RegisterSessionWithHarness("unknownconv", upstream.URL, "antigravity-unknown", harnessAntigravity, true)

	post := func(body []byte) {
		t.Helper()
		resp, err := http.Post(
			fmt.Sprintf("http://127.0.0.1:%d/p/unknownconv/v1/chat/completions", s.Port()),
			"application/json",
			bytes.NewReader(body),
		)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	body := chatFoldBody(t, 4, 8001)
	post(body)
	if !bytes.Equal(captured, body) {
		t.Fatal("unregistered conversation was rewritten")
	}
	// A title-generation request has no marker at all and takes the same path.
	markerless := bytes.Replace(body, []byte("Conversation ID: "+testConversationID), nil, 1)
	post(markerless)
	if !bytes.Equal(captured, markerless) {
		t.Fatal("marker-less chat request was rewritten")
	}
	if saving := s.SessionContextSaving("antigravity-unknown"); saving.Requests != 0 {
		t.Fatalf("unregistered traffic wrote %d ledger rows", saving.Requests)
	}
}

func TestAntigravityConversationID(t *testing.T) {
	body := []byte(`{"messages":[{"role":"system","content":[{"text":"identity\nConversation ID: ` + testConversationID + `\nmore"}]}]}`)
	if got := antigravityConversationID(body); got != testConversationID {
		t.Fatalf("conversation id = %q, want %q", got, testConversationID)
	}
	if got := antigravityConversationID([]byte(`{"messages":[]}`)); got != "" {
		t.Fatalf("missing marker = %q, want empty", got)
	}
	if got := antigravityConversationID([]byte("Conversation ID: not-a-uuid")); got != "" {
		t.Fatalf("malformed id = %q, want empty", got)
	}
}
