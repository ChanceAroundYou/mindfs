package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// chatFoldBody builds a Chat Completions history with `rounds` answered tool
// calls, each carrying a result of `size` bytes in its `output` field.
func chatFoldBody(t *testing.T, rounds, size int) []byte {
	t.Helper()
	messages := []any{
		map[string]any{"role": "system", "content": []any{map[string]any{"text": "identity"}}},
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

// TestSetSessionFoldAllowedPausesSharedProcessFolding pins the control the pool
// uses when two Antigravity conversations end up behind one shared `agy acp`
// process: folding must be switchable off on an already-registered token so
// their fold state and ledger do not mix.
func TestSetSessionFoldAllowedPausesSharedProcessFolding(t *testing.T) {
	s, err := NewServer()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithHarness("tok", "https://example.invalid", "antigravity-a", harnessAntigravity, true)
	if !s.SessionFoldAllowed("tok") {
		t.Fatal("registered session should start foldable")
	}
	if !s.SetSessionFoldAllowed("tok", false) {
		t.Fatal("known token should accept the pause")
	}
	if s.SessionFoldAllowed("tok") {
		t.Fatal("folding should be paused")
	}
	if s.SetSessionFoldAllowed("unknown", false) {
		t.Fatal("unknown token must not report success")
	}
}
