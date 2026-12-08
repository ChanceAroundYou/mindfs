package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadBodyLimitRejectsInsteadOfTruncating(t *testing.T) {
	const limit = 8

	body, oversize, err := readBodyWithLimit(strings.NewReader("12345678"), limit)
	if err != nil {
		t.Fatalf("under-limit read: %v", err)
	}
	if oversize {
		t.Fatalf("under-limit body reported oversize")
	}
	if string(body) != "12345678" {
		t.Fatalf("under-limit body = %q", body)
	}

	body, oversize, err = readBodyWithLimit(strings.NewReader("1234567890"), limit)
	if err != nil {
		t.Fatalf("over-limit read: %v", err)
	}
	if !oversize {
		t.Fatalf("over-limit body not reported")
	}
	if body != nil {
		// Returning the 9 bytes it happened to read would recreate the silent
		// truncation this guard replaces.
		t.Fatalf("over-limit body = %q, want nil", body)
	}
}

func TestWriteBodyTooLargeIsActionable(t *testing.T) {
	rec := httptest.NewRecorder()
	writeBodyTooLarge(rec)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body is not JSON: %v (%q)", err, rec.Body.String())
	}
	if !strings.Contains(got["detail"], "128 MiB") {
		t.Fatalf("detail = %q, want the limit and an action", got["detail"])
	}
}

func TestUpstreamErrorDiagnostics(t *testing.T) {
	body := []byte(`{"input":[{"type":"input_image"},{"type":"input_text"},{"type":"input_image"}]}`)
	if got := countInputImages(body); got != 2 {
		t.Fatalf("input images = %d, want 2", got)
	}

	header := http.Header{}
	header.Set("x-request-id", "req-123")
	if got := upstreamRequestID(header); got != "req-123" {
		t.Fatalf("request id = %q", got)
	}
	if got := upstreamRequestID(http.Header{}); got != "-" {
		t.Fatalf("missing request id = %q, want -", got)
	}
}

// The production failure this pins: a Codex thread grew past 32 MiB. The old
// reader cut the body at exactly 32 MiB, the cut JSON failed the fold scan, and
// the truncation was forwarded upstream, which answered `{"detail":"Bad
// Request"}` on every retry. The thread could no longer compact, so it stayed
// stuck. The body must be read whole and folded instead.
func TestCodexRequestPastFormerBodyCapIsFolded(t *testing.T) {
	var forwarded []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(codexUsageEvent))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(codexFoldConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterProvider("llmux", upstream.URL+"/v1")
	s.RegisterThread("thread-large", "codex-key-large")

	body := largeCodexBody(6, 7<<20)
	if int64(len(body)) <= 32<<20 {
		t.Fatalf("fixture is %d bytes, want more than the old 32 MiB cap", len(body))
	}
	postCodexThread(t, s, "session-id", "thread-large", body)

	if !json.Valid(forwarded) {
		t.Fatalf("forwarded body is not valid JSON (%d bytes): it was truncated", len(forwarded))
	}
	t.Logf("forwarded %d of %d bytes", len(forwarded), len(body))
	if int64(len(forwarded)) >= 32<<20 {
		t.Fatalf("forwarded %d bytes; the oversized history was not folded", len(forwarded))
	}
	if int64(len(forwarded)) >= int64(len(body))/2 {
		t.Fatalf("forwarded %d of %d bytes, want most of the history folded", len(forwarded), len(body))
	}
}

func largeCodexBody(rounds, size int) []byte {
	var b strings.Builder
	b.WriteString(`{"model":"gpt-6-luna","store":false,"input":[`)
	for i := 0; i < rounds; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		call := fmt.Sprintf("c%d", i)
		b.WriteString(`{"type":"custom_tool_call","call_id":"` + call + `","name":"exec","input":"ls"},`)
		b.WriteString(`{"type":"custom_tool_call_output","call_id":"` + call + `","output":[{"type":"input_text","text":"`)
		b.WriteString(strings.Repeat("A", size))
		b.WriteString(`"}]}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}
