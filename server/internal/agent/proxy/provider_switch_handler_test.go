package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestHandleProviderStripsEncryptedReasoningForSwitchedThread(t *testing.T) {
	forwarded := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		forwarded <- string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp"}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)

	post := func(threadID, body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
		req.Header.Set("session-id", threadID)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handleProvider(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		return <-forwarded
	}

	s.RegisterThread("thread-switched", "session-key")
	s.MarkProviderSwitch("thread-switched")
	got := post("thread-switched", switchedThreadBody)
	if strings.Contains(got, "encrypted_content") || strings.Contains(got, `"type":"reasoning"`) {
		t.Fatalf("encrypted reasoning reached upstream: %s", got)
	}
	if !bytes.Equal([]byte(got), []byte(`{"model":"gpt-6","store":false,"input":[`+
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},`+
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`+
		`]}`)) {
		t.Fatalf("unexpected forwarded body: %s", got)
	}

	s.RegisterThread("thread-normal", "session-key-2")
	unchanged := post("thread-normal", switchedThreadBody)
	if unchanged != switchedThreadBody {
		t.Fatalf("normal thread body was rewritten: %s", unchanged)
	}
}

// A thread that was already forked onto the new provider before this fix
// shipped carries the old ciphertext without any marker. The upstream then
// rejects the first turn with invalid_encrypted_content. The proxy must retry
// once without the ciphertext and remember the thread for later turns.
func TestHandleProviderRecoversFromInvalidEncryptedContent(t *testing.T) {
	const payload = `{"error":{"code":"invalid_encrypted_content","message":"The encrypted content for item amsg_1 could not be verified.","type":"invalid_request_error"}}`
	t.Run("direct", func(t *testing.T) {
		checkEncryptedRecovery(t, http.StatusBadRequest, payload, true)
	})
	t.Run("llmux", func(t *testing.T) {
		checkEncryptedRecovery(t, http.StatusBadGateway, "Provider returned 400 Bad Request: "+payload, true)
	})
	t.Run("unwrapped", func(t *testing.T) {
		checkEncryptedRecovery(t, http.StatusBadGateway, payload, false)
	})
	t.Run("other error mentions code", func(t *testing.T) {
		checkEncryptedRecovery(t, http.StatusBadGateway, `Provider returned 400 Bad Request: {"error":{"code":"other","message":"invalid_encrypted_content"}}`, false)
	})
	t.Run("large gateway response", func(t *testing.T) {
		checkEncryptedRecovery(t, http.StatusBadGateway, strings.Repeat("x", 300*1024), false)
	})
}

func checkEncryptedRecovery(t *testing.T, status int, failure string, recoverable bool) {
	t.Helper()
	const input = `{"input":[{"type":"agent_message","id":"amsg_1","content":[` +
		`{"type":"input_text","text":"keep"},{"type":"encrypted_content","encrypted_content":"old"}]}]}`
	var mu sync.Mutex
	var received []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "encrypted_content") {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, failure)
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp"}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-legacy-fork", "session-key")

	req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(input))
	req.Header.Set("session-id", "thread-legacy-fork")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleProvider(rec, req)
	if !recoverable {
		mu.Lock()
		defer mu.Unlock()
		if rec.Code != status || rec.Body.String() != failure || len(received) != 1 || s.ProviderSwitchMarked("thread-legacy-fork") {
			t.Fatalf("unexpected recovery or altered response: status=%d bytes=%d requests=%d", rec.Code, rec.Body.Len(), len(received))
		}
		return
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	got := append([]string(nil), received...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("upstream requests = %d, want 2 (%v)", len(got), got)
	}
	if strings.Contains(got[1], "encrypted_content") || !strings.Contains(got[1], "keep") {
		t.Fatalf("unexpected retry body: %s", got[1])
	}
	if !s.providerSwitchedThread("thread-legacy-fork") {
		t.Fatalf("thread not remembered after recovery")
	}

	// The next turn must strip proactively instead of failing again.
	req2 := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(input))
	req2.Header.Set("session-id", "thread-legacy-fork")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	s.handleProvider(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second turn status = %d body = %s", rec2.Code, rec2.Body.String())
	}
	mu.Lock()
	total := len(received)
	mu.Unlock()
	if total != 3 {
		t.Fatalf("upstream requests after second turn = %d, want 3 (no second retry)", total)
	}
}

// Fork marks the thread before the first request, so a poisoned thread always
// carries the marker. The recovery used to bail out on it, which left the
// safety net gated twice by the same fact. It is still attempted exactly once:
// once the proactive strip has emptied the body, a 400 with the same marker
// finds nothing left to remove and must not be retried with identical bytes.
func TestHandleProviderMarkedThreadDoesNotRetryIdenticalBody(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_encrypted_content"}}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-marked", "session-key")
	s.MarkProviderSwitch("thread-marked")

	body := `{"input":[{"type":"reasoning","id":"rs_1","encrypted_content":"abc"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
	req.Header.Set("session-id", "thread-marked")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleProvider(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Fatalf("upstream requests = %d, want 1 (proactive strip already emptied it, no identical retry)", requests)
	}
}

// Stripping is not limited to the carriers the old predicate knew about: a
// member named encrypted_content is removed wherever it hides, so the turn
// succeeds on the first request instead of relying on the 400 safety net.
func TestHandleProviderStripsNestedCiphertextBeforeForwarding(t *testing.T) {
	var mu sync.Mutex
	var received []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "encrypted_content") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_encrypted_content"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp"}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-unknown-shape", "session-key")
	s.MarkProviderSwitch("thread-unknown-shape")

	// 密文挂在不认识的成员下：旧判据看不到，按成员名递归剥离才能清掉。
	body := `{"input":[{"type":"agent_message","id":"amsg_1",` +
		`"content":[{"type":"input_text","text":"hi"}],` +
		`"proprietary_blob":{"encrypted_content":"SeCrEt"}}]}`
	req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
	req.Header.Set("session-id", "thread-unknown-shape")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleProvider(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	got := append([]string(nil), received...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("upstream requests = %d, want 1 (%v)", len(got), got)
	}
	if strings.Contains(got[0], "encrypted_content") {
		t.Fatalf("forward still carried ciphertext: %s", got[0])
	}
	if !strings.Contains(got[0], `"text":"hi"`) {
		t.Fatalf("forward dropped visible payload: %s", got[0])
	}
}

func TestHandleProviderDoesNotRetryWithoutCiphertext(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_encrypted_content"}}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-plain", "session-key")

	body := `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
	req.Header.Set("session-id", "thread-plain")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleProvider(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Fatalf("upstream requests = %d, want 1 (nothing to strip, no retry)", requests)
	}
}

// marker 是永久的。若每轮都无范围剥离，切换后新 provider 自己的密文也会被删，
// 长会话的加密推理 / 多智能体 payload / compaction 摘要会静默丢失。首个切换
// 请求把当时在途的密文值记进快照，之后只删这些值。
func TestHandleProviderStripsOnlySnapshotCiphertext(t *testing.T) {
	forwarded := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		forwarded <- string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp"}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-scoped", "session-key")
	s.MarkProviderSwitch("thread-scoped")

	post := func(body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
		req.Header.Set("session-id", "thread-scoped")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handleProvider(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		return <-forwarded
	}

	first := post(`{"input":[{"type":"reasoning","id":"rs_old","encrypted_content":"OLD"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	if strings.Contains(first, "OLD") {
		t.Fatalf("first pass kept old ciphertext: %s", first)
	}
	ids, ok := s.providerSwitchCiphertextIDs("thread-scoped")
	if !ok || len(ids) != 1 {
		t.Fatalf("snapshot = %v ok=%v, want one fingerprint", ids, ok)
	}

	// 旧密文照删，新 provider 自己产出的密文必须原样转发。
	second := post(`{"input":[` +
		`{"type":"reasoning","id":"rs_old","encrypted_content":"OLD"},` +
		`{"type":"reasoning","id":"rs_new","encrypted_content":"NEW"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	if strings.Contains(second, "OLD") {
		t.Fatalf("old ciphertext still forwarded: %s", second)
	}
	if !strings.Contains(second, `"encrypted_content":"NEW"`) {
		t.Fatalf("new provider ciphertext was stripped: %s", second)
	}
}

// 首个切换请求本来就没有密文时也要落一个空快照。否则之后每一轮都被当成
// 「首个请求」无范围剥离，把新 provider 的密文删光。
func TestHandleProviderSnapshotsEmptyFirstPass(t *testing.T) {
	forwarded := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		forwarded <- string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp"}`))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer s.Close()
	s.RegisterProvider("chatgpt", upstream.URL)
	s.RegisterThread("thread-empty", "session-key")
	s.MarkProviderSwitch("thread-empty")

	post := func(body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/c/chatgpt/responses", strings.NewReader(body))
		req.Header.Set("session-id", "thread-empty")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handleProvider(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		return <-forwarded
	}

	post(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	ids, ok := s.providerSwitchCiphertextIDs("thread-empty")
	if !ok || len(ids) != 0 {
		t.Fatalf("snapshot = %v ok=%v, want an initialised empty snapshot", ids, ok)
	}

	body := `{"input":[{"type":"reasoning","id":"rs_new","encrypted_content":"NEW"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	// The item id is still dropped — every provider-switched thread sends the
	// stateless shape — but the new provider's ciphertext must survive.
	got := post(body)
	if !strings.Contains(got, `"encrypted_content":"NEW"`) {
		t.Fatalf("new provider ciphertext was stripped after an empty snapshot: %s", got)
	}
	if strings.Contains(got, `"id":"rs_new"`) {
		t.Fatalf("item id survived the provider-switch strip: %s", got)
	}
}
