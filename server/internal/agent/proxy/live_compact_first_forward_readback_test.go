package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func newFirstForwardReadbackServer(t *testing.T, archiveDir string) (*Server, func() []byte) {
	t.Helper()
	return newFirstForwardReadbackServerFor(t, archiveDir, "ffread", "session-ff-read")
}

func newFirstForwardReadbackServerFor(t *testing.T, archiveDir, token, sessionKey string) (*Server, func() []byte) {
	t.Helper()
	cfg := LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	}
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = body
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100}}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(func() {
		upstream.Close()
		_ = s.Close()
	})
	s.RegisterSessionWithKey(token, upstream.URL, sessionKey)
	return s, func() []byte {
		mu.Lock()
		defer mu.Unlock()
		return append([]byte(nil), captured...)
	}
}

var pointerArchiveRE = regexp.MustCompile(`archive=([^ \n"\\]+)`)

func archivePathFromForwarded(t *testing.T, forwarded []byte) (string, string) {
	t.Helper()
	match := pointerArchiveRE.FindSubmatch(forwarded)
	if len(match) != 2 {
		t.Fatalf("pointer missing archive path: %s", forwarded)
	}
	path := string(match[1])
	index := strings.LastIndex(path, "/")
	if index < 0 {
		index = strings.LastIndex(path, `\`)
	}
	name := path[index+1:]
	return path, name
}

func readbackRoundBody(t *testing.T, text, toolName string, input map[string]any, result string) []byte {
	t.Helper()
	return wireBody(t, []any{
		userText("please inspect the service log"),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_ff", "name": "Bash", "input": map[string]any{"command": "tail app.log"}},
		}},
		userToolResult("toolu_ff", text, false),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_rb", "name": toolName, "input": input},
		}},
		userToolResult("toolu_rb", result, false),
	})
}

func jsonQuoted(value string) []byte {
	data, _ := json.Marshal(value)
	return data
}

func TestFirstForwardReadbackKeepsFullAndRangeContent(t *testing.T) {
	text := firstForwardProxyText()
	rangeStart, rangeEnd := 100, 400
	rangeText := text[rangeStart:rangeEnd]
	readBack := func(t *testing.T, s *Server, forwarded func() []byte, body []byte, wantResult string) {
		t.Helper()
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", body); status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		got := forwarded()
		if count := bytes.Count(got, []byte(fold.PointerMarker)); count != 1 {
			t.Fatalf("forwarded pointer count = %d, want old round only: %s", count, got)
		}
		if !bytes.Contains(got, jsonQuoted(wantResult)) {
			t.Fatalf("read-back result not forwarded verbatim")
		}
	}

	t.Run("read_full", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		archivePath, _ := archivePathFromForwarded(t, forwarded())
		body := readbackRoundBody(t, text, "Read", map[string]any{"file_path": archivePath}, text)
		readBack(t, s, forwarded, body, text)
	})

	t.Run("read_range", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		archivePath, _ := archivePathFromForwarded(t, forwarded())
		body := readbackRoundBody(t, text, "Read",
			map[string]any{"file_path": archivePath, "offset": rangeStart, "limit": rangeEnd - rangeStart}, rangeText)
		readBack(t, s, forwarded, body, rangeText)
	})

	t.Run("shell_cat_full", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		archivePath, _ := archivePathFromForwarded(t, forwarded())
		body := readbackRoundBody(t, text, "Bash", map[string]any{"command": "cat " + archivePath}, text)
		readBack(t, s, forwarded, body, text)
	})

	t.Run("shell_sed_range", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		archivePath, _ := archivePathFromForwarded(t, forwarded())
		lines := strings.Split(text, "\n")
		rangeText := strings.Join(lines[:5], "\n")
		body := readbackRoundBody(t, text, "Bash",
			map[string]any{"command": "sed -n '1,5p' " + archivePath}, rangeText)
		readBack(t, s, forwarded, body, rangeText)
	})

	t.Run("http_endpoint_range", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		archivePath, archiveName := archivePathFromForwarded(t, forwarded())
		readPath := "/p/ffread/context/read?archive=" + url.QueryEscape(archiveName) +
			fmt.Sprintf("&offset=%d&limit=%d", rangeStart, rangeEnd-rangeStart)
		status, readBody, _ := proxyRead(t, s, readPath, nil)
		if status != http.StatusOK || string(readBody) != rangeText {
			t.Fatalf("range read status=%d body=%q", status, readBody)
		}
		_ = archivePath
		body := readbackRoundBody(t, text, "WebFetch",
			map[string]any{"url": "/context/read?archive=" + url.QueryEscape(archiveName) +
				fmt.Sprintf("&offset=%d&limit=%d", rangeStart, rangeEnd-rangeStart)}, string(readBody))
		readBack(t, s, forwarded, body, rangeText)
	})

	t.Run("shell_curl_endpoint", func(t *testing.T) {
		archiveDir := filepath.Join(t.TempDir(), "context")
		s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
		if status := proxyPOST(t, s, "/p/ffread/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
			t.Fatalf("first status = %d", status)
		}
		_, archiveName := archivePathFromForwarded(t, forwarded())
		readURL := fmt.Sprintf("http://127.0.0.1:%d/p/ffread/context/read?archive=%s&offset=%d&limit=%d",
			s.Port(), url.QueryEscape(archiveName), rangeStart, rangeEnd-rangeStart)
		status, readBody, _ := proxyRead(t, s, readURL[strings.Index(readURL, "/p/"):], nil)
		if status != http.StatusOK || string(readBody) != rangeText {
			t.Fatalf("shell curl range read status=%d body=%q", status, readBody)
		}
		body := readbackRoundBody(t, text, "Bash", map[string]any{"command": "curl -s '" + readURL + "'"}, string(readBody))
		readBack(t, s, forwarded, body, rangeText)
	})
}

func TestFirstForwardReadbackRejectsUnownedAssociations(t *testing.T) {
	text := firstForwardProxyText()
	archiveDir := filepath.Join(t.TempDir(), "context")
	cfg := LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	}
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("owner", upstream.URL, "session-owner")
	s.RegisterSessionWithKey("other", upstream.URL, "session-other")
	if status := proxyPOST(t, s, "/p/owner/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
		t.Fatalf("owner first status = %d", status)
	}
	archivePath, archiveName := archivePathFromForwarded(t, forwarded())

	if status, _, _ := proxyRead(t, s, "/p/other/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusForbidden {
		t.Fatalf("cross-session read endpoint status = %d", status)
	}
	quoted := jsonQuoted(text)
	cases := []struct {
		name  string
		token string
		tool  string
		input map[string]any
	}{
		{name: "other_session_read", token: "other", tool: "Read", input: map[string]any{"file_path": archivePath}},
		{name: "outside_archive_dir", token: "owner", tool: "Read", input: map[string]any{"file_path": "/tmp/elsewhere/" + archiveName}},
		{name: "non_reader_shell", token: "owner", tool: "Bash", input: map[string]any{"command": "echo " + archivePath}},
		{name: "shell_outside_dir", token: "owner", tool: "Bash", input: map[string]any{"command": "cat /tmp/elsewhere/" + archiveName}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := wireBody(t, []any{
				userText("please inspect the service log"),
				map[string]any{"role": "assistant", "content": []any{
					map[string]any{"type": "tool_use", "id": "toolu_bad", "name": tc.tool, "input": tc.input},
				}},
				userToolResult("toolu_bad", text, false),
			})
			if status := proxyPOST(t, s, "/p/"+tc.token+"/v1/messages", body); status != http.StatusOK {
				t.Fatalf("status = %d", status)
			}
			got := forwarded()
			if !bytes.Contains(got, []byte(fold.PointerMarker)) || bytes.Contains(got, quoted) {
				t.Fatalf("unowned read-back was exempted from compaction: %s", got)
			}
		})
	}
}

func freshPreserveCheck(t *testing.T, body []byte) {
	t.Helper()
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, forwarded := newFirstForwardReadbackServer(t, archiveDir)
	if status := proxyPOST(t, s, "/p/ffread/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	got := forwarded()
	if bytes.Contains(got, []byte(fold.PointerMarker)) {
		t.Fatalf("protected content was compacted into a pointer")
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("protected request changed: got %d bytes want %d", len(got), len(body))
	}
}

func TestFirstForwardContentProtection(t *testing.T) {
	text := firstForwardProxyText()
	bodyFor := func(t *testing.T, user, toolName string, input map[string]any, result string) []byte {
		t.Helper()
		return wireBody(t, []any{
			userText(user),
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_protect", "name": toolName, "input": input},
			}},
			userToolResult("toolu_protect", result, false),
		})
	}
	t.Run("user_keep_full_chinese", func(t *testing.T) {
		freshPreserveCheck(t, bodyFor(t, "请保留全文", "Bash", map[string]any{"command": "tail app.log"}, text))
	})
	t.Run("user_verbatim_chinese", func(t *testing.T) {
		freshPreserveCheck(t, bodyFor(t, "请把日志从头到尾一字不漏地发给我", "Bash", map[string]any{"command": "tail app.log"}, text))
	})
	t.Run("experiment_measurements_json", func(t *testing.T) {
		rows := make([]map[string]any, 301)
		for i := range rows {
			rows[i] = map[string]any{
				"trial": i, "measurement": 0.125 + float64(i)*0.001,
				"temperature": 293.15 + float64(i)*0.01, "sample": "A",
			}
		}
		data, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		freshPreserveCheck(t, bodyFor(t, "inspect the experiment data", "Bash",
			map[string]any{"command": "cat measurements.json"}, string(data)))
	})
	t.Run("unknown_semantic_json", func(t *testing.T) {
		object := map[string]any{}
		for i := 0; i < 120; i++ {
			object[fmt.Sprintf("field_%03d", i)] = strings.Repeat("opaque-semantic-", 3) + fmt.Sprintf("%d", i)
		}
		data, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) <= 4096 {
			t.Fatalf("fixture too small: %d", len(data))
		}
		freshPreserveCheck(t, bodyFor(t, "inspect the config data", "Bash",
			map[string]any{"command": "cat opaque.json"}, string(data)))
	})
	t.Run("test_failure_hidden_in_middle", func(t *testing.T) {
		lines := make([]string, 0, 1001)
		for i := 0; i < 500; i++ {
			lines = append(lines, fmt.Sprintf("--- PASS: TestCase%03d (0.01s) ok", i))
		}
		lines = append(lines, "--- FAIL: TestMiddle (0.02s) expected 1 got 0")
		for i := 500; i < 1000; i++ {
			lines = append(lines, fmt.Sprintf("--- PASS: TestCase%03d (0.01s) ok", i))
		}
		freshPreserveCheck(t, bodyFor(t, "run the test suite", "Bash",
			map[string]any{"command": "go test ./..."}, strings.Join(lines, "\n")))
	})
}

func TestFirstForwardReadbackResponsesAndChatAdapters(t *testing.T) {
	text := firstForwardProxyText()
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
		_, _ = fmt.Fprint(w, `{"id":"resp_rb","object":"response","status":"completed"}`)
	}))
	defer upstream.Close()
	s.RegisterProvider("llmux", upstream.URL+"/v1")
	s.RegisterThread("thread-rb", "session-responses-rb")
	initial, err := json.Marshal(map[string]any{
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
	if status := postProviderWithHeader(t, s, "/c/llmux/v1/responses", "thread-rb", initial); status != http.StatusOK {
		t.Fatalf("responses status = %d", status)
	}
	archivePath, _ := archivePathFromForwarded(t, captured)
	rangeStart, rangeEnd := 50, 150
	rangeText := text[rangeStart:rangeEnd]
	readBody, err := json.Marshal(map[string]any{
		"model": "gpt-6-luna", "store": false,
		"input": []any{
			map[string]any{"type": "custom_tool_call", "call_id": "c1", "name": "Bash", "input": `{"command":"tail app.log"}`},
			map[string]any{"type": "custom_tool_call_output", "call_id": "c1", "output": []any{
				map[string]any{"type": "input_text", "text": text},
			}},
			map[string]any{"type": "custom_tool_call", "call_id": "c2", "name": "Read",
				"input": fmt.Sprintf(`{"file_path":%q,"offset":%d,"limit":%d}`, archivePath, rangeStart, rangeEnd-rangeStart)},
			map[string]any{"type": "custom_tool_call_output", "call_id": "c2", "output": []any{
				map[string]any{"type": "input_text", "text": rangeText},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status := postProviderWithHeader(t, s, "/c/llmux/v1/responses", "thread-rb", readBody); status != http.StatusOK {
		t.Fatalf("responses readback status = %d", status)
	}
	if count := bytes.Count(captured, []byte(fold.PointerMarker)); count != 1 || !bytes.Contains(captured, jsonQuoted(rangeText)) {
		t.Fatalf("responses read-back not preserved: pointers=%d body=%s", count, captured)
	}

	// Chat adapter uses tool_calls.arguments as an encoded JSON string.
	token := "ffchatrb"
	convID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	s.RegisterSessionWithHarness(token, upstream.URL, "session-chat-rb", harnessAntigravity, true)
	s.RegisterConversation(token, convID, "session-chat-rb", true)
	chatMessages := func(extra ...any) []any {
		messages := []any{
			map[string]any{"role": "system", "content": []any{map[string]any{"text": "identity\nConversation ID: " + convID}}},
			map[string]any{"role": "user", "content": "inspect the log"},
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_0", "type": "function",
				"function": map[string]any{"name": "run", "arguments": `{"command":"tail app.log"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "call_0", "content": text},
		}
		return append(messages, extra...)
	}
	chatBody, err := json.Marshal(map[string]any{"model": "gemini-3.1-pro-preview", "stream": true, "messages": chatMessages()})
	if err != nil {
		t.Fatal(err)
	}
	if status := proxyPOST(t, s, "/p/"+token+"/v1/chat/completions", chatBody); status != http.StatusOK {
		t.Fatalf("chat first status = %d", status)
	}
	chatArchivePath, _ := archivePathFromForwarded(t, captured)
	chatRead, err := json.Marshal(map[string]any{
		"model": "gemini-3.1-pro-preview", "stream": true,
		"messages": chatMessages(
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "run", "arguments": fmt.Sprintf(`{"command":"cat %s"}`, chatArchivePath)},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": rangeText},
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	if status := proxyPOST(t, s, "/p/"+token+"/v1/chat/completions", chatRead); status != http.StatusOK {
		t.Fatalf("chat readback status = %d", status)
	}
	if count := bytes.Count(captured, []byte(fold.PointerMarker)); count != 1 || !bytes.Contains(captured, jsonQuoted(rangeText)) {
		t.Fatalf("chat read-back not preserved: pointers=%d body=%s", count, captured)
	}
}

func TestFirstForwardReadbackSurvivesRestart(t *testing.T) {
	text := firstForwardProxyText()
	archiveDir := filepath.Join(t.TempDir(), "context")
	cfg := LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	}
	first, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	upstream, _ := startCaptureUpstream(t)
	first.RegisterSessionWithKey("restart", upstream.URL, "session-restart-read")
	if status := proxyPOST(t, first, "/p/restart/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
		t.Fatalf("first status = %d", status)
	}
	state := first.sessionFirstForward("restart")
	if state == nil || len(state.ProtectedNames()) == 0 {
		first.Close()
		t.Fatal("first-forward state was not persisted")
	}
	archiveName := state.ProtectedNames()[0]
	archivePath := filepath.Join(archiveDir, archiveName)
	if info, err := os.Stat(archivePath); err != nil || info.Size() != int64(len(text)) {
		first.Close()
		t.Fatalf("archive missing or incomplete: %v", err)
	}
	first.Close()

	restarted, forwarded := newFirstForwardReadbackServerFor(t, archiveDir, "restart", "session-restart-read")
	if status := proxyPOST(t, restarted, "/p/restart/v1/messages", firstForwardMessagesBody(t, text)); status != http.StatusOK {
		t.Fatalf("restart first status = %d", status)
	}
	body := readbackRoundBody(t, text, "Read", map[string]any{"file_path": archivePath}, text)
	if status := proxyPOST(t, restarted, "/p/restart/v1/messages", body); status != http.StatusOK {
		t.Fatalf("restart readback status = %d", status)
	}
	got := forwarded()
	if count := bytes.Count(got, []byte(fold.PointerMarker)); count != 1 || !bytes.Contains(got, jsonQuoted(text)) {
		t.Fatalf("restart read-back not preserved: pointers=%d", count)
	}
}
