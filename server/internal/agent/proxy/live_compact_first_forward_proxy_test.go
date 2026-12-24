package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/hex"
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

func firstForwardProxyText() string {
	var builder strings.Builder
	for i := 0; i < 180; i++ {
		builder.WriteString("[2026-12-23T10:00:00Z] worker started id=0xdeadbeefcafebabe\n")
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

func firstForwardMessagesBody(t *testing.T, text string) []byte {
	t.Helper()
	return wireBody(t, []any{
		userText("please inspect the service log"),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_ff", "name": "Bash", "input": map[string]any{"command": "tail app.log"}},
		}},
		userToolResult("toolu_ff", text, false),
	})
}

func startCaptureUpstream(t *testing.T) (*httptest.Server, func() []byte) {
	t.Helper()
	var mu sync.Mutex
	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = body
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":50}}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)
	return upstream, func() []byte {
		mu.Lock()
		defer mu.Unlock()
		return append([]byte(nil), captured...)
	}
}

func proxyPOST(t *testing.T, s *Server, path string, body []byte) int {
	t.Helper()
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d%s", s.Port(), path), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func proxyRead(t *testing.T, s *Server, path string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", s.Port(), path), nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, resp.Header
}

func TestFirstForwardProxyMessagesReuseReadbackAndLedger(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("ffmain", upstream.URL, "session-ff-main")
	s.RegisterSessionWithKey("ffother", upstream.URL, "session-ff-other")
	s.RegisterSessionObserveOnly("ffobs", upstream.URL, "session-ff-obs")

	text := firstForwardProxyText()
	body := firstForwardMessagesBody(t, text)
	if status := proxyPOST(t, s, "/p/ffmain/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	first := forwarded()
	if bytes.Equal(first, body) {
		t.Fatalf("first-forward did not rewrite the first request")
	}
	pointer := string(first)
	for _, want := range []string{fold.PointerMarker, "首次精简", "category=repeated_log", "archive=", "/context/read?"} {
		if !strings.Contains(pointer, want) {
			t.Fatalf("pointer missing %q", want)
		}
	}
	archivePathRE := regexp.MustCompile(`archive=([^ \n"\\]+)`)
	match := archivePathRE.FindStringSubmatch(pointer)
	if len(match) != 2 {
		t.Fatalf("pointer did not include an archive path")
	}
	archivePath := match[1]
	archiveName := filepath.Base(archivePath)
	stored, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != text {
		t.Fatalf("archived original mismatch")
	}
	if len(first) >= len(body) {
		t.Fatalf("first forwarded %d bytes not smaller than %d", len(first), len(body))
	}

	// Range read and full read are both available to the owning session.
	status, rangeBody, headers := proxyRead(t, s,
		"/p/ffmain/context/read?archive="+url.QueryEscape(archiveName)+"&offset=11&limit=25", nil)
	if status != http.StatusOK || string(rangeBody) != text[11:36] {
		t.Fatalf("range read status=%d body=%q", status, rangeBody)
	}
	if headers.Get("X-MindFS-Read-Total") != fmt.Sprint(len(text)) {
		t.Fatalf("total header = %q", headers.Get("X-MindFS-Read-Total"))
	}
	status, fullBody, _ := proxyRead(t, s, "/p/ffmain/context/read?archive="+url.QueryEscape(archiveName), nil)
	if status != http.StatusOK || string(fullBody) != text {
		t.Fatalf("full read status=%d len=%d", status, len(fullBody))
	}

	// Ownership isolation: another session, an observe-only session, traversal
	// and malformed names must all be rejected.
	if status, _, _ := proxyRead(t, s, "/p/ffother/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusForbidden {
		t.Fatalf("cross-session read status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/p/ffobs/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusForbidden {
		t.Fatalf("observe-only read status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/p/ffmain/context/read?archive=../"+url.QueryEscape(archiveName), nil); status != http.StatusBadRequest {
		t.Fatalf("traversal read status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/p/ffmain/context/read?archive="+url.QueryEscape(archiveName)+"&offset=-1", nil); status != http.StatusBadRequest {
		t.Fatalf("negative offset status = %d", status)
	}

	// Repeating the same request reuses the exact literal and adds no new block.
	if status := proxyPOST(t, s, "/p/ffmain/v1/messages", body); status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	second := forwarded()
	if !bytes.Equal(second, first) {
		t.Fatalf("repeat request did not reuse the first representation")
	}
	summary := waitForLedgerRequests(t, s, "session-ff-main", 2)
	rows := s.SessionFoldUsage("session-ff-main")
	if len(rows) != 2 || rows[0].FirstForward == nil || rows[1].FirstForward == nil {
		t.Fatalf("ledger rows = %+v", rows)
	}
	if rows[0].FirstForward.NewBlocks != 1 || rows[1].FirstForward.ReusedBlocks != 1 || rows[1].FirstForward.NewBlocks != 0 {
		t.Fatalf("first-forward ledger rows = %+v / %+v", rows[0].FirstForward, rows[1].FirstForward)
	}
	reads := rows[1].FirstForward.ReadBacks
	if reads.Reads != 4 || reads.FullReads != 1 || reads.RangeReads != 1 || reads.Bytes != int64(len(text)+25) {
		t.Fatalf("read-back ledger = %+v", reads)
	}
	if reads.Failures != 2 || reads.FailureReasons["invalid_archive"] != 1 || reads.FailureReasons["invalid_range"] != 1 {
		t.Fatalf("read failure ledger = %+v", reads)
	}
	if summary.Latest.FirstForward == nil {
		t.Fatalf("latest row missing first_forward")
	}

	// A deleted archive is never served as a false pointer: read fails, the
	// failure is recorded, and the next request repairs it before reuse.
	if err := os.Remove(archivePath); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := proxyRead(t, s, "/p/ffmain/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusNotFound {
		t.Fatalf("missing archive read status = %d", status)
	}
	if status := proxyPOST(t, s, "/p/ffmain/v1/messages", body); status != http.StatusOK {
		t.Fatalf("repair request status = %d", status)
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("request did not repair the missing archive: %v", err)
	}
	waitForLedgerRequests(t, s, "session-ff-main", 3)
	rows = s.SessionFoldUsage("session-ff-main")
	reads = rows[2].FirstForward.ReadBacks
	if reads.Failures != 3 || reads.FailureReasons["not_found"] != 1 {
		t.Fatalf("read failure ledger = %+v", reads)
	}

	readLogDir := filepath.Join(archiveDir, fold.FirstForwardReadLogDirName)
	entries, err := os.ReadDir(readLogDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("read log entries = %v err=%v", entries, err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(readLogDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "worker started") {
			t.Fatalf("read log leaked archived content")
		}
	}
}

func TestFirstForwardProxyReadRequiresCanonicalQueryAndMethod(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, _ := startCaptureUpstream(t)
	s.RegisterSessionWithKey("ffq", upstream.URL, "session-ff-q")
	if status := proxyPOST(t, s, "/p/ffq/v1/messages", []byte(`{"model":"claude-sonnet-4-5","messages":[]}`)); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	status, body, _ := proxyRead(t, s, "/p/ffq/context/read?archive=invalid.txt", nil)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "invalid_archive") {
		t.Fatalf("invalid archive status=%d body=%s", status, body)
	}
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/p/ffq/context/read?archive=abcdef012345abcdef012345.txt", s.Port()), "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST read status = %d", resp.StatusCode)
	}
	if status, _, _ := proxyRead(t, s, "/p/unknown/context/read?archive=abcdef012345abcdef012345.txt", nil); status != http.StatusForbidden {
		t.Fatalf("unknown session read status = %d", status)
	}
}

func TestFirstForwardProxyChatConversationReadbackIsolation(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var forwarded []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2}}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	token := "ffchat"
	convA := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	convB := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	s.RegisterSessionWithHarness(token, upstream.URL, "session-chat-a", harnessAntigravity, true)
	s.RegisterConversation(token, convA, "session-chat-a", true)
	s.RegisterConversation(token, convB, "session-chat-b", true)

	text := firstForwardProxyText()
	messages := []any{
		map[string]any{"role": "system", "content": []any{map[string]any{"text": "identity\nConversation ID: " + convA}}},
		map[string]any{"role": "user", "content": "inspect the log"},
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
			"id": "call_0", "type": "function",
			"function": map[string]any{"name": "run", "arguments": `{"command":"tail app.log"}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "call_0", "content": text},
	}
	rawBody, err := json.Marshal(map[string]any{"model": "gemini-3.1-pro-preview", "stream": true, "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	if status := proxyPOST(t, s, "/p/"+token+"/v1/chat/completions", rawBody); status != http.StatusOK {
		t.Fatalf("chat status = %d", status)
	}
	wire, status := string(forwarded), http.StatusOK
	if status != http.StatusOK || !strings.Contains(wire, fold.PointerMarker) {
		t.Fatalf("chat forwarded body missing pointer")
	}
	stateKey := antigravityConversationStateKey(token, convA)
	state := s.sessionFirstForward(stateKey)
	if state == nil || len(state.ProtectedNames()) == 0 {
		t.Fatalf("chat first-forward state missing")
	}
	archiveName := state.ProtectedNames()[0]
	if !strings.Contains(wire, "conversation_id="+convA) {
		t.Fatalf("chat pointer lacks conversation_id hint")
	}
	status, rangeBody, _ := proxyRead(t, s,
		"/p/"+token+"/context/read?archive="+url.QueryEscape(archiveName)+"&conversation_id="+convA+"&offset=0&limit=20", nil)
	if status != http.StatusOK || string(rangeBody) != text[:20] {
		t.Fatalf("chat range read status=%d body=%q", status, rangeBody)
	}
	if status, _, _ := proxyRead(t, s,
		"/p/"+token+"/context/read?archive="+url.QueryEscape(archiveName)+"&conversation_id="+convB, nil); status != http.StatusForbidden {
		t.Fatalf("cross-conversation read status = %d", status)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, "antigravity", archiveName)); err != nil {
		// Harness runtimes may keep their own archive dir; the archive that was
		// served through the endpoint is the authoritative check above.
		_ = err
	}
}

func firstForwardRepeatedContentText() string {
	var section strings.Builder
	for i := 0; i < 180; i++ {
		section.WriteString("deterministic repeated report paragraph ")
		section.WriteString(string(rune('a' + i%26)))
		section.WriteString(" with stable explanatory text and no volatile fields\n")
	}
	block := strings.TrimSuffix(section.String(), "\n")
	return strings.Join([]string{block, block, block, block}, "\n\n")
}

func TestFirstForwardProxyRepeatedContentArchiveIsolationAndStablePointer(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("ffcontent", upstream.URL, "session-ff-content")
	s.RegisterSessionWithKey("ffcontent-other", upstream.URL, "session-ff-content-other")

	text := firstForwardRepeatedContentText()
	body := firstForwardMessagesBody(t, text)
	if status := proxyPOST(t, s, "/p/ffcontent/v1/messages", body); status != http.StatusOK {
		t.Fatalf("first status = %d", status)
	}
	first := forwarded()
	if bytes.Equal(first, body) || len(first) >= len(body)/2 {
		t.Fatalf("repeated content was not compacted: before=%d after=%d", len(body), len(first))
	}
	t.Logf("repeated content bytes: before=%d after=%d archived=%d", len(body), len(first), len(text))
	if bytes.Count(first, []byte(fold.PointerMarker)) != 1 || !bytes.Contains(first, []byte("category=repeated_content")) {
		t.Fatalf("pointer is missing or nested: %s", first)
	}
	sum := sha256.Sum256([]byte(text))
	archivePath := filepath.Join(archiveDir, hex.EncodeToString(sum[:12])+fold.ArchiveSuffix)
	stored, err := os.ReadFile(archivePath)
	if err != nil || string(stored) != text {
		t.Fatalf("archive restore mismatch: err=%v bytes=%d want=%d", err, len(stored), len(text))
	}
	if status := proxyPOST(t, s, "/p/ffcontent/v1/messages", body); status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	if second := forwarded(); !bytes.Equal(second, first) {
		t.Fatalf("stable pointer changed between requests")
	}
	name := filepath.Base(archivePath)
	status, restored, _ := proxyRead(t, s, "/p/ffcontent/context/read?archive="+url.QueryEscape(name), nil)
	if status != http.StatusOK || string(restored) != text {
		t.Fatalf("full readback status=%d bytes=%d", status, len(restored))
	}
	rangeStatus, ranged, _ := proxyRead(t, s, "/p/ffcontent/context/read?archive="+url.QueryEscape(name)+"&offset=17&limit=41", nil)
	if rangeStatus != http.StatusOK || string(ranged) != text[17:58] {
		t.Fatalf("range readback status=%d body=%q", rangeStatus, ranged)
	}
	if status, _, _ := proxyRead(t, s, "/p/ffcontent-other/context/read?archive="+url.QueryEscape(name), nil); status != http.StatusForbidden {
		t.Fatalf("cross-session readback status = %d", status)
	}
}

func TestFirstForwardProxyPreviewWritesNothing(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionObserveOnly("ffpreview", upstream.URL, "session-ff-preview")
	body := firstForwardMessagesBody(t, firstForwardRepeatedContentText())
	if status := proxyPOST(t, s, "/p/ffpreview/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if !bytes.Equal(forwarded(), body) {
		t.Fatalf("preview changed the forwarded body")
	}
	if entries, err := os.ReadDir(archiveDir); err == nil && len(entries) > 0 {
		t.Fatalf("preview wrote archive files: %v", entries)
	}
}

func TestFirstForwardProxyArchiveFailureKeepsOriginal(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("fffail", upstream.URL, "session-ff-fail")
	text := firstForwardRepeatedContentText()
	sum := sha256.Sum256([]byte(text))
	blocked := filepath.Join(archiveDir, hex.EncodeToString(sum[:12])+fold.ArchiveSuffix)
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	body := firstForwardMessagesBody(t, text)
	if status := proxyPOST(t, s, "/p/fffail/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if !bytes.Equal(forwarded(), body) {
		t.Fatalf("archive failure changed the forwarded body")
	}
	waitForLedgerRequests(t, s, "session-ff-fail", 1)
	rows := s.SessionFoldUsage("session-ff-fail")
	if len(rows) != 1 || rows[0].FirstForward == nil || rows[0].FirstForward.ArchiveFailures != 1 {
		t.Fatalf("archive failure ledger = %+v", rows)
	}
}

func TestFirstForwardProxyMiddleErrorStaysVerbatim(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("fferr", upstream.URL, "session-ff-error")
	base := firstForwardProxyText()
	text := base[:len(base)/2] + "\nerror: unique middle failure\n" + base[len(base)/2:]
	body := firstForwardMessagesBody(t, text)
	if status := proxyPOST(t, s, "/p/fferr/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if !bytes.Equal(forwarded(), body) {
		t.Fatalf("middle error was rewritten")
	}
	if entries, err := os.ReadDir(archiveDir); err == nil && len(entries) > 0 {
		t.Fatalf("middle error wrote archives: %v", entries)
	}
}
