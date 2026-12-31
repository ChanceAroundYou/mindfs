package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestAGYNativeRegistrationIsolation(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.AGYNativeEnabled() {
		t.Fatal("native compact disabled")
	}
	s.RegisterAGYNative("native")
	if !s.IsAGYNative("native") {
		t.Fatal("token not registered")
	}
	if !s.RegisterConversation("native", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "session", true) {
		t.Fatal("conversation registration failed")
	}
	for _, path := range []string{"/p/native/v1/messages", "/p/native/context/read?archive=abcdef012345abcdef012345.txt"} {
		status, _, _ := proxyRead(t, s, path, nil)
		if status != http.StatusForbidden {
			t.Fatalf("%s: status %d", path, status)
		}
	}
	s.RegisterSessionWithKey("native", "http://127.0.0.1:1", "other")
	if s.IsAGYNative("native") {
		t.Fatal("replaced token remains native")
	}
	s.UnregisterSession("native")
}

func TestAGYNativePostToolUse(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	s.RegisterAGYNative("native")
	s.RegisterConversation("native", id, "session", true)
	output := strings.Repeat("ok  \texample.com/pkg0\t0.031s\r\n", 500)
	result := "Command exited with code 0.\n\nCommand output:\n" + output
	event := map[string]any{
		"hookEventName": "PostToolUse", "conversationId": id, "rootConversationId": id,
		"lastUserInput": "summarize", "toolCall": map[string]any{
			"name": "run_command", "id": "call_1", "args": map[string]any{"CommandLine": "go test ./..."},
		}, "error": "", "result": result,
	}
	post := func(token string) map[string]string {
		t.Helper()
		b, _ := json.Marshal(event)
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/agy/post-tool-use", s.Port()), bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := post("native")["overwriteResult"]
	if got == "" || strings.Contains(got, "GET /context/read") {
		t.Fatalf("missing or invalid pointer: %q", got)
	}
	if !strings.Contains(got, "Command exited with code 0.") || !strings.Contains(got, "按需用 run_command") || !strings.Contains(got, "sed -n") || strings.Contains(got, "Read ") || strings.Contains(got, " input=") {
		t.Fatalf("incorrect pointer instructions or status: %q", got)
	}
	match := regexp.MustCompile(`size=([0-9,]+)B`).FindStringSubmatch(got)
	if len(match) != 2 {
		t.Fatalf("missing archive size: %q", got)
	}
	size, err := strconv.Atoi(strings.ReplaceAll(match[1], ",", ""))
	if err != nil || size != len(result) || !strings.Contains(got, fmt.Sprintf("lines=%d ", strings.Count(result, "\n"))) {
		t.Fatalf("pointer does not describe full archived result: %q", got)
	}
	if view := s.AGYNativeCompactSnapshot("native", id, "session"); view.Results != 1 || view.TotalSavedBytes != len(result)-len(got) {
		t.Fatalf("native accounting: %+v", view)
	}
	if _, err := s.SetAGYNativeCompactEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("disabled hook folded")
	}
	if _, err := s.SetAGYNativeCompactEnabled(true); err != nil {
		t.Fatal(err)
	}
	state := s.sessionFirstForward(antigravityConversationStateKey("native", id))
	names := state.ProtectedNames()
	if len(names) != 1 {
		t.Fatalf("protected archives: %v", names)
	}
	path := filepath.Join(s.harnessRuntimeFor(harnessAntigravity).archive.Dir(), names[0])
	b, err := os.ReadFile(path)
	if err != nil || string(b) != result {
		t.Fatalf("archive mismatch: %v", err)
	}
	event["toolCall"] = map[string]any{"name": "run_command", "id": "call_2", "args": map[string]any{"CommandLine": "cat " + path}}
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("readback folded")
	}
	event["toolCall"] = map[string]any{"name": "run_command", "id": "call_2b", "args": map[string]any{"CommandLine": "cat " + filepath.Base(path)}}
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("relative readback folded")
	}
	event["toolCall"] = map[string]any{"name": "run_command", "id": "call_3", "args": map[string]any{"CommandLine": "go test ./..."}}
	event["result"] = strings.Replace(result, "code 0", "code 1", 1)
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("failure folded")
	}
	event["result"] = result
	event["rootConversationId"] = "ffffffff-ffff-ffff-ffff-ffffffffffff"
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("conflicting conversation folded")
	}
	event["rootConversationId"] = id
	event["lastUserInput"] = "give full output verbatim"
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("verbatim request folded")
	}
	event["lastUserInput"] = "summarize"
	if got := post("wrong")["overwriteResult"]; got != "" {
		t.Fatal("unknown token folded")
	}
	delete(event, "lastUserInput")
	if got := post("native")["overwriteResult"]; got != "" {
		t.Fatal("incomplete event folded")
	}
}

type agyBlockedBody struct {
	started chan struct{}
	resume  chan struct{}
	body    *bytes.Reader
}

func (b *agyBlockedBody) Read(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
		<-b.resume
	}
	return b.body.Read(p)
}
func (b *agyBlockedBody) Close() error { return nil }

func TestAGYNativeRebindDuringBody(t *testing.T) {
	for _, change := range []string{"conversation", "token"} {
		t.Run(change, func(t *testing.T) {
			s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
			s.RegisterAGYNative("native")
			s.RegisterConversation("native", id, "old", true)
			event := map[string]any{
				"hookEventName": "PostToolUse", "conversationId": id, "rootConversationId": id,
				"lastUserInput": "summarize", "toolCall": map[string]any{
					"name": "run_command", "id": "call", "args": map[string]any{"CommandLine": "go test ./..."},
				}, "error": "", "result": "Command exited with code 0.\n\nCommand output:\n" + strings.Repeat("ok  \texample.com/pkg0\t0.031s\n", 500),
			}
			data, _ := json.Marshal(event)
			body := &agyBlockedBody{started: make(chan struct{}), resume: make(chan struct{}), body: bytes.NewReader(data)}
			req := httptest.NewRequest(http.MethodPost, "/agy/post-tool-use", nil)
			req.Body = body
			req.Header.Set("Authorization", "Bearer native")
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { s.handleAGYPostToolUse(rec, req); close(done) }()
			<-body.started
			if change == "token" {
				s.RegisterAGYNative("native")
			}
			s.RegisterConversation("native", id, "new", true)
			close(body.resume)
			<-done
			if strings.TrimSpace(rec.Body.String()) != "{}" {
				t.Fatalf("late event applied: %s", rec.Body.String())
			}
			if state := s.sessionFirstForward(antigravityConversationStateKey("native", id)); len(state.ProtectedNames()) != 0 {
				t.Fatal("late event archived")
			}
		})
	}
}

func TestAGYNativeRejectsOversizeInvalidAndDisabled(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	s.RegisterAGYNative("native")
	s.RegisterConversation("native", id, "allowed", true)
	event := map[string]any{
		"hookEventName": "PostToolUse", "conversationId": id, "rootConversationId": id,
		"lastUserInput": "summarize", "toolCall": map[string]any{
			"name": "run_command", "id": "call", "args": map[string]any{"CommandLine": "go test ./..."},
		}, "error": "", "result": "Command exited with code 0.\n\nCommand output:\n" + strings.Repeat("ok  \texample.com/pkg0\t0.031s\n", 500),
	}
	data, _ := json.Marshal(event)
	for _, tc := range []struct {
		name, token string
		body        []byte
	}{
		{"unknown", "unknown", data}, {"oversize", "native", bytes.Repeat([]byte("x"), agyEventMaxBytes+1)}, {"invalid utf8", "native", []byte{0xff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/agy/post-tool-use", bytes.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			s.handleAGYPostToolUse(rec, req)
			if strings.TrimSpace(rec.Body.String()) != "{}" {
				t.Fatalf("unexpected response: %s", rec.Body.String())
			}
		})
	}
}

func TestAGYNativeIndependentGates(t *testing.T) {
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	no := false
	cases := []struct {
		name                                  string
		mode                                  string
		allowed                               bool
		first                                 *bool
		failure, brake, highSavings, wantFold bool
	}{
		{name: "enabled", mode: LiveCompactOn, allowed: true, wantFold: true},
		{name: "restricted", mode: LiveCompactOn},
		{name: "off", mode: LiveCompactOff, allowed: true},
		{name: "shadow", mode: LiveCompactShadow, allowed: true},
		{name: "first forward off", mode: LiveCompactOn, allowed: true, first: &no},
		{name: "archive failure", mode: LiveCompactOn, allowed: true, failure: true},
		{name: "emergency brake", mode: LiveCompactOn, allowed: true, brake: true},
		{name: "insufficient savings", mode: LiveCompactOn, allowed: true, highSavings: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := LiveCompactConfig{Mode: tc.mode, ArchiveEnabled: true, ArchiveDir: filepath.Join(dir, "archive"), FirstForward: tc.first}
			if tc.failure {
				cfg.ArchiveDir = filepath.Join(dir, "file", "archive")
				if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.brake {
				cfg.DisableFile = filepath.Join(dir, "disable")
				if err := os.WriteFile(cfg.DisableFile, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.highSavings {
				cfg.FirstForwardMinSavings = 1 << 20
			}
			s, err := NewServerWithLiveCompact(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.RegisterAGYNative("native")
			s.RegisterConversation("native", id, "session", tc.allowed)
			event := map[string]any{
				"hookEventName": "PostToolUse", "conversationId": id, "rootConversationId": id,
				"lastUserInput": "summarize", "toolCall": map[string]any{
					"name": "run_command", "id": "call", "args": map[string]any{"CommandLine": "go test ./..."},
				}, "error": "", "result": "Command exited with code 0.\n\nCommand output:\n" + strings.Repeat("ok  \texample.com/pkg0\t0.031s\n", 500),
			}
			data, _ := json.Marshal(event)
			req := httptest.NewRequest(http.MethodPost, "/agy/post-tool-use", bytes.NewReader(data))
			req.Header.Set("Authorization", "Bearer native")
			rec := httptest.NewRecorder()
			s.handleAGYPostToolUse(rec, req)
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if (got["overwriteResult"] != "") != tc.wantFold {
				t.Fatalf("unexpected response: %s", rec.Body.String())
			}
		})
	}
}
