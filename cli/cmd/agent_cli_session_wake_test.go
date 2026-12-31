package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAgentCLISessionWakeScheduleAndStatus(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.RequestURI()
		if r.Body != nil {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			b, _ := json.Marshal(body)
			gotBody = string(b)
		}
		_, _ = w.Write([]byte(`{"id":"wake-1","due_at":"2026-12-31T12:00:00Z","prompt":"提示","status":"scheduled"}`))
	}, "")
	var out, errOut strings.Builder
	code := agentCLISession([]string{"wake", "--after", "10m", "提示", "更完整", "--json"}, client, &out, &errOut)
	if code != exitOK || gotMethod != http.MethodPost || gotPath != "/local/api/agent/session-wake" {
		t.Fatalf("code=%d method=%s path=%s stderr=%q", code, gotMethod, gotPath, errOut.String())
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil || body["after"] != "10m" || body["prompt"] != "提示 更完整" {
		t.Fatalf("body=%s err=%v", gotBody, err)
	}
	if !strings.Contains(out.String(), `"id":"wake-1"`) {
		t.Fatalf("--json was not honored at end of args: %q", out.String())
	}
}

func TestAgentCLISessionWakeCancelWithoutIDUsesCurrentID(t *testing.T) {
	var calls []string
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"wake-1","due_at":"2026-12-31T12:00:00Z","prompt":"提示","status":"scheduled"}`))
			return
		}
		_, _ = w.Write([]byte(`null`))
	}, "")
	var out, errOut strings.Builder
	code := agentCLISession([]string{"wake", "cancel"}, client, &out, &errOut)
	if code != exitOK || strings.Join(calls, ",") != "GET /local/api/agent/session-wake,DELETE /local/api/agent/session-wake?id=wake-1" {
		t.Fatalf("code=%d calls=%v stderr=%q", code, calls, errOut.String())
	}
}

func TestAgentCLISessionWakeRejectsInvalidArgs(t *testing.T) {
	for _, args := range [][]string{{"wake", "--after", "0s", "hi"}, {"wake", "--after", "1m"}, {"wake", "cancel", "a", "b"}, {"wake", "other"}} {
		var out, errOut strings.Builder
		code := agentCLISession(args, &agentCLIClient{}, &out, &errOut)
		if code != exitUsage {
			t.Errorf("args=%v exit=%d stderr=%q", args, code, errOut.String())
		}
	}
}

func TestAgentCLISessionWakeCancelConflictReturnsDenied(t *testing.T) {
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"wake-1","status":"waiting"}`))
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"session wake conflict"}`))
	}, "")
	var out, errOut strings.Builder
	if code := agentCLISession([]string{"wake", "cancel"}, client, &out, &errOut); code != exitDenied {
		t.Fatalf("exit=%d want %d stderr=%q", code, exitDenied, errOut.String())
	}
}

func TestAgentCLISessionWakeRejectsRootAndNodeScope(t *testing.T) {
	for _, client := range []*agentCLIClient{{root: "mindfs"}, {node: "fn"}} {
		var out, errOut strings.Builder
		code := agentCLISession([]string{"wake", "status"}, client, &out, &errOut)
		if code != exitUsage || !strings.Contains(errOut.String(), "不接受 --root 或 --node") {
			t.Errorf("client=%+v exit=%d stderr=%q", client, code, errOut.String())
		}
	}
	for _, args := range [][]string{{"wake", "status", "--root", "mindfs"}, {"wake", "status", "--node", "fn"}} {
		var out, errOut strings.Builder
		code := agentCLISession(args, &agentCLIClient{}, &out, &errOut)
		if code != exitUsage {
			t.Errorf("args=%v exit=%d stderr=%q", args, code, errOut.String())
		}
	}
}
