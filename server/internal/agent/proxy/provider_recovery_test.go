package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesHandlerRecoveryAccounting(t *testing.T) {
	for _, twice := range []bool{false, true} {
		t.Run(fmt.Sprint(twice), func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow, ArchiveDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.RegisterProvider("llmux", "http://synthetic.invalid/v1")
			s.RegisterThread("recovery-thread", "session-meta")
			calls := 0
			old := http.DefaultTransport
			http.DefaultTransport = responsesTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				b, _ := io.ReadAll(r.Body)
				if calls > 1 && bytes.Contains(b, []byte(`"encrypted_content"`)) {
					t.Fatal("retry retained ciphertext")
				}
				status := 200
				text := codexStreamWithUsage(42, 10, 2)
				if calls == 1 {
					status = 502
					text = `Provider returned 400 Bad Request: {"error":{"code":"invalid_encrypted_content"}}`
				} else if calls == 2 && twice {
					status = 404
					text = unresolvableItemMarker
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(text))}, nil
			})
			defer func() { http.DefaultTransport = old }()
			body := `{"model":"x","input":[{"type":"reasoning","id":"rs_x","encrypted_content":"opaque"}]}`
			req := httptest.NewRequest("POST", "/c/llmux/v1/responses", strings.NewReader(body))
			req.Header.Set("session-id", "recovery-thread")
			w := httptest.NewRecorder()
			s.handleProvider(w, req)
			wantCalls, wantRecovery := 2, "replaced"
			if twice {
				wantCalls = 3
				wantRecovery = "replaced_twice"
			}
			if calls != wantCalls || w.Code != 200 || w.Body.String() != codexStreamWithUsage(42, 10, 2) {
				t.Fatalf("calls=%d status=%d body=%q", calls, w.Code, w.Body.String())
			}
			row := waitLiveCompactMetadata(t, dir, 1)[0]
			if row.GatewayClass != "wrapped_invalid_encrypted" || row.Recovery != wantRecovery || row.StreamOutcome != "complete" || row.ActualContextTokens != -1 || row.Projection == nil || row.Projection.Acceptance != "recovery_replaced" {
				t.Fatalf("record=%+v projection=%+v", row, row.Projection)
			}
		})
	}
}

func TestResponsesHandlerRecoveryRejectedAndFailed(t *testing.T) {
	for _, tc := range []struct {
		name, body, request, gateway, recovery string
		fail                                   bool
	}{
		{"near match", `Provider returned 400 Bad Request: {"error":{"code":"invalid_encrypted_content_extra"}}`, `{"input":[{"encrypted_content":"a"}]}`, "unmatched", "", false},
		{"no removable", `Provider returned 400 Bad Request: {"error":{"code":"invalid_encrypted_content"}}`, `{"input":[]}`, "wrapped_invalid_encrypted", "", false},
		{"retry failed", `Provider returned 400 Bad Request: {"error":{"code":"invalid_encrypted_content"}}`, `{"input":[{"type":"reasoning","encrypted_content":"a"}]}`, "wrapped_invalid_encrypted", "retry_failed", true},
		{"oversize", strings.Repeat("x", 256*1024+1), `{"input":[{"encrypted_content":"a"}]}`, "uninspectable", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow, ArchiveDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.RegisterProvider("llmux", "http://synthetic.invalid/v1")
			s.RegisterThread("recovery-thread", "session-meta")
			calls := 0
			old := http.DefaultTransport
			http.DefaultTransport = responsesTestTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: 502, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			defer func() { http.DefaultTransport = old }()
			req := httptest.NewRequest("POST", "/c/llmux/v1/responses", strings.NewReader(tc.request))
			req.Header.Set("session-id", "recovery-thread")
			w := httptest.NewRecorder()
			s.handleProvider(w, req)
			expected := 1
			if tc.fail {
				expected = 2
			}
			if calls != expected || w.Code != 502 || w.Body.String() != tc.body {
				t.Fatalf("calls=%d status=%d length=%d", calls, w.Code, w.Body.Len())
			}
			row := waitLiveCompactMetadata(t, dir, 1)[0]
			if row.GatewayClass != tc.gateway || row.Recovery != tc.recovery || row.StreamOutcome != "http_error" {
				t.Fatalf("gateway=%s recovery=%s outcome=%s", row.GatewayClass, row.Recovery, row.StreamOutcome)
			}
		})
	}
}
