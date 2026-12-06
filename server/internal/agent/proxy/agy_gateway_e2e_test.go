package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestAgyGatewayEndToEnd is the operator-run proof that the real CLI speaks the
// Chat Completions route this proxy folds. It needs `agy` installed and skips
// otherwise; CI and normal `go test` do not pay for the subprocess.
func TestAgyGatewayEndToEnd(t *testing.T) {
	if os.Getenv("MINDFS_RUN_AGY_E2E") != "1" {
		t.Skip("set MINDFS_RUN_AGY_E2E=1 to run the real-CLI end-to-end check")
	}
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Skip("agy not installed")
	}
	big := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(big, []byte(strings.Repeat("line "+strings.Repeat("x", 80)+"\n", 1200)), 0o600); err != nil {
		t.Fatal(err)
	}

	const sessionKey = "antigravity-agy-e2e"
	const token = "agyee2etoken"
	var mu sync.Mutex
	chats := 0
	var captured [][]byte
	var s *Server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// `agy` names its ACP conversation in the system prompt; the pool knows
		// that id at session open, and here the test stands in for the pool.
		if id := antigravityConversationID(body); id != "" {
			s.RegisterConversation(token, id, sessionKey, true)
		}
		mu.Lock()
		chats++
		n := chats
		captured = append(captured, body)
		mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
			_, _ = fmt.Fprint(w, `{"data":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n <= 2 {
			args, _ := json.Marshal(map[string]string{"Path": big})
			fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_e2e_%d\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":%q}}]},\"finish_reason\":null}]}\n\n", n, string(args))
			fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5}}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"DONE\"},\"finish_reason\":null}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3000,\"completion_tokens\":2,\"prompt_tokens_details\":{\"cached_tokens\":2500}}}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	s, err = NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithHarness(token, upstream.URL, sessionKey, harnessAntigravity, true)

	cmd := exec.Command(agy, "--dangerously-skip-permissions", "--model", "gemini-3.1-pro-preview", "-p", "read "+big+" then say DONE")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(),
		"AGY_LLM_GATEWAY_URL="+fmt.Sprintf("http://127.0.0.1:%d/p/%s", s.Port(), token),
		"AGY_LLM_GATEWAY_WIRE_PROTOCOL=openai",
		"AGY_LLM_GATEWAY_MODELS=gemini-3.1-pro-preview",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agy: %v\n%s", err, out)
	}

	mu.Lock()
	defer mu.Unlock()
	if chats < 3 {
		t.Fatalf("chat requests = %d, want at least 3", chats)
	}
	second := captured[2]
	if !bytes.Contains(second, []byte("[MindFS live-compact]")) {
		preview := second
		if len(preview) > 800 {
			preview = preview[:800]
		}
		t.Fatalf("second request was not folded: %s", preview)
	}
	waitLedgerRequests(t, s, sessionKey, 1)
	saving := s.SessionContextSaving(sessionKey)
	if saving.Requests != 1 {
		t.Fatalf("ledger requests = %d, want 1", saving.Requests)
	}
	t.Logf("agy end-to-end folded %d bytes; usage input=%d cache_read=%d", saving.TotalSavedBytes, saving.Latest.UsageInput, saving.Latest.UsageCacheRead)
}
