package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func postProviderWithHeader(t *testing.T, s *Server, path, threadID string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", s.Port(), path), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if threadID != "" {
		req.Header.Set("session-id", threadID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func TestFirstForwardProxyResponsesAdapterAndThreadOwnership(t *testing.T) {
	archiveDir := t.TempDir()
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"resp_ff","object":"response","status":"completed"}`)
	}))
	defer upstream.Close()
	s.RegisterProvider("llmux", upstream.URL+"/v1")
	s.RegisterThread("thread-ff", "session-responses-ff")
	s.RegisterThread("thread-other", "session-responses-other")

	text := firstForwardProxyText()
	body, err := json.Marshal(map[string]any{
		"model": "gpt-6-luna", "store": false,
		"input": []any{
			map[string]any{"type": "custom_tool_call", "call_id": "c1", "name": "Bash", "input": `{"command":"tail app.log"}`},
			map[string]any{"type": "custom_tool_call_output", "call_id": "c1", "output": []any{
				map[string]any{"type": "input_text", "text": text},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status := postProviderWithHeader(t, s, "/c/llmux/v1/responses", "thread-ff", body); status != http.StatusOK {
		t.Fatalf("responses status = %d", status)
	}
	forwarded := string(captured)
	if !strings.Contains(forwarded, fold.PointerMarker) || !strings.Contains(forwarded, "首次精简") {
		t.Fatalf("responses request missing first-forward pointer")
	}
	if len(captured) >= len(body) {
		t.Fatalf("responses forwarded %d not smaller than %d", len(captured), len(body))
	}
	archiveRE := regexp.MustCompile(`archive=([^ \n"\\]+)`)
	match := archiveRE.FindStringSubmatch(forwarded)
	if len(match) != 2 {
		t.Fatalf("responses pointer missing archive path")
	}
	archiveName := match[1][strings.LastIndex(match[1], "/")+1:]

	headers := map[string]string{"session-id": "thread-ff"}
	status, readBody, _ := proxyRead(t, s,
		"/c/llmux/v1/context/read?archive="+url.QueryEscape(archiveName)+"&offset=5&limit=17", headers)
	if status != http.StatusOK || string(readBody) != text[5:22] {
		t.Fatalf("responses range read status=%d body=%q", status, readBody)
	}
	if status, _, _ := proxyRead(t, s, "/c/llmux/v1/context/read?archive="+url.QueryEscape(archiveName), map[string]string{"session-id": "thread-other"}); status != http.StatusForbidden {
		t.Fatalf("cross-thread read status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/c/llmux/v1/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusForbidden {
		t.Fatalf("missing thread read status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/c/llmux/v1/context/read?archive="+url.QueryEscape(archiveName), map[string]string{"session-id": "unknown"}); status != http.StatusForbidden {
		t.Fatalf("unknown thread read status = %d", status)
	}

	// A second identical request reuses the same compacted representation.
	if status := postProviderWithHeader(t, s, "/c/llmux/v1/responses", "thread-ff", body); status != http.StatusOK {
		t.Fatalf("second responses status = %d", status)
	}
	if string(captured) != forwarded {
		t.Fatalf("responses repeat request did not reuse literal")
	}
}
