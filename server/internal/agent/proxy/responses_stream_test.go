package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesStreamTerminalBoundaries(t *testing.T) {
	event := `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":3},"output_tokens":2}}}` + "\n\n"
	for _, tc := range []struct {
		name, body, want string
		err              error
	}{
		{"normal", event, "complete", io.EOF},
		{"cancel after terminal", event, "complete_read_canceled", context.Canceled},
		{"missing terminal", `data: {"type":"response.created"}` + "\n\n", "missing_terminal", io.EOF},
		{"missing usage", `data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n", "missing_usage", io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newResponsesStream()
			s.Write([]byte(tc.body))
			got, _ := s.result(tc.err, false, false)
			if got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

type responsesTestReader struct {
	data []byte
	same bool
}

func (r *responsesTestReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		if r.same && len(r.data) == 0 {
			return n, context.Canceled
		}
		return n, nil
	}
	return 0, context.Canceled
}
func (r *responsesTestReader) Close() error { return nil }

type responsesTestTransport func(*http.Request) (*http.Response, error)

func (f responsesTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestResponsesHandlerCanceledAfterTerminal(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow, ArchiveDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.RegisterProvider("llmux", "http://synthetic.invalid/v1")
			s.RegisterThread("thread-meta", "session-meta")
			stream := codexStreamWithUsage(42, 10, 2)
			old := http.DefaultTransport
			http.DefaultTransport = responsesTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &responsesTestReader{data: []byte(stream), same: same}}, nil
			})
			defer func() { http.DefaultTransport = old }()
			req := httptest.NewRequest("POST", "/c/llmux/v1/responses", bytes.NewReader(codexTestBody()))
			req.Header.Set("session-id", "thread-meta")
			w := httptest.NewRecorder()
			s.handleProvider(w, req)
			if w.Code != 200 || w.Body.String() != stream {
				t.Fatalf("forwarding status=%d body=%q", w.Code, w.Body.String())
			}
			row := waitLiveCompactMetadata(t, dir, 1)[0]
			want := "complete_read_canceled"
			actual := 42
			if same {
				want = "canceled"
				actual = -1
			}
			if row.StreamOutcome != want || row.ActualContextTokens != actual {
				t.Fatalf("row outcome=%s actual=%d", row.StreamOutcome, row.ActualContextTokens)
			}
		})
	}
}

func TestResponsesStreamRejectsAmbiguousEvents(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"missing terminal after usage", `data: {"type":"response.created","response":{"usage":{"input_tokens":5}}}` + "\n\n", "missing_terminal"},
		{"usage from prior frame", `data: {"type":"response.created","response":{"usage":{"input_tokens":5}}}` + "\n\n" + `data: {"type":"response.completed","response":{}}` + "\n\n", "missing_usage"},
		{"failed", `data: {"type":"response.failed","response":{"error":{"message":"x"}}}` + "\n\n", "upstream_failed"},
		{"negative", `data: {"type":"response.completed","response":{"usage":{"input_tokens":-1}}}` + "\n\n", "invalid_usage"},
		{"cache overflow", `data: {"type":"response.completed","response":{"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":2}}}}` + "\n\n", "invalid_usage"},
		{"duplicate", `data: {"type":"response.completed","response":{"usage":{"input_tokens":1,"input_tokens":2}}}` + "\n\n", "malformed"},
		{"truncated", `data: {"type":"response.completed"}`, "malformed"},
		{"oversize", "data: " + strings.Repeat("x", defaultUsageLineLimit+1) + "\n\n", "oversize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newResponsesStream()
			for _, b := range []byte(tc.body) {
				_, _ = s.Write([]byte{b})
			}
			got, totals := s.result(io.EOF, false, false)
			if got != tc.want || totals.Seen {
				t.Fatalf("got=%s seen=%v", got, totals.Seen)
			}
		})
	}
}

type responsesShortWriter struct {
	header   http.Header
	flushErr bool
}

func (w *responsesShortWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *responsesShortWriter) WriteHeader(int) {}
func (w *responsesShortWriter) Write(p []byte) (int, error) {
	if w.flushErr {
		return len(p), nil
	}
	return len(p) - 1, nil
}
func (w *responsesShortWriter) FlushError() error { return io.ErrClosedPipe }
func TestResponsesStreamCopyFailures(t *testing.T) {
	event := codexStreamWithUsage(42, 10, 2)
	for _, flush := range []bool{false, true} {
		s := newResponsesStream()
		re, we, same := copyResponses(&responsesShortWriter{flushErr: flush}, strings.NewReader(event), s)
		got, totals := s.result(re, we, same)
		if got != "write_error" || totals.Seen {
			t.Fatalf("flush=%v outcome=%s totals=%+v", flush, got, totals)
		}
	}
	for _, err := range []error{io.ErrUnexpectedEOF, context.DeadlineExceeded} {
		s := newResponsesStream()
		_, _ = s.Write([]byte(event))
		got, totals := s.result(err, false, false)
		if got != "read_error" || totals.Seen {
			t.Fatalf("err=%v outcome=%s", err, got)
		}
	}
}

func TestResponsesFragmentedTerminalPresence(t *testing.T) {
	stream := "event: response.completed\r\ndata: {\"response\":\r\ndata: {\"prompt_cache_options\":{\"ttl\":\"1h\"},\"usage\":{\"input_tokens\":10}}}\r\n\r\n"
	s := newResponsesStream()
	for _, b := range []byte(stream) {
		s.Write([]byte{b})
	}
	got, u := s.result(io.EOF, false, false)
	if got != "complete" || u.ContextTokens() != 10 || u.seenRead || u.seenWrite || u.seenOutput || u.CacheTTL != "1h" {
		t.Fatal(got, u)
	}
	for _, bad := range []string{
		stream + stream,
		stream + "event: response.failed\r\n",
		"event: response.failed\r\n" + stream,
		strings.Replace(stream, `"input_tokens":10`, `"input_tokens":10,"INPUT_TOKENS":11`, 1),
		strings.Replace(stream, `"input_tokens":10`, `"input_tokens":10,"cache_read_input_tokens":8,"cache_creation_input_tokens":3`, 1),
		strings.Replace(stream, `"usage"`, `"error":{"message":"failed"},"usage"`, 1),
	} {
		scanner := newResponsesStream()
		scanner.Write([]byte(bad))
		if outcome, totals := scanner.result(io.EOF, false, false); totals.Seen {
			t.Fatalf("accepted conflict: %s", outcome)
		}
	}
}
