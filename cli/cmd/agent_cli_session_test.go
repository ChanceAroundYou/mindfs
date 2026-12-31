package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// session 子命令是薄客户端：路由到 /local/api/agent/sessions 网关、拼查询参数、
// 带 sender 信封、--wait 用 20s 分片循环。签名锁定见 M2 接口契约 §2.5。

func newSessionTestClient(t *testing.T, h http.HandlerFunc, node string) *agentCLIClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &agentCLIClient{baseURL: srv.URL, localToken: "ltok", http: srv.Client(), node: node}
}

func runSessionCLI(t *testing.T, h http.HandlerFunc, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := agentCLISession(args, newSessionTestClient(t, h, ""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestAgentCLISessionUsageListsSubcommands(t *testing.T) {
	var stdout, stderr strings.Builder
	agentCLISession([]string{"--help"}, &agentCLIClient{}, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	for _, sub := range []string{"list", "get", "read", "create", "send", "fork", "compact", "archive", "delete", "repoint", "diagnose", "wake"} {
		if !strings.Contains(out, sub) {
			t.Errorf("session usage missing subcommand %q:\n%s", sub, out)
		}
	}
	if !strings.Contains(out, "--wait") || !strings.Contains(out, "--timeout") {
		t.Errorf("session usage missing --wait/--timeout:\n%s", out)
	}
}

func TestAgentCLISessionUnknownOrMissing(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}, {"list", "junk", "extra"}} {
		code, _, stderr := runSessionCLI(t, func(http.ResponseWriter, *http.Request) {
			t.Error("gateway must not be called on usage error")
		}, args...)
		if code != exitUsage {
			t.Errorf("%v exit=%d want %d, stderr=%s", args, code, exitUsage, stderr)
		}
	}
}

// 契约必含：覆盖全部子命令路由与 --node 透传，且不破坏存量 `<rootid> -task <n>`。
func TestCLISessionSubcommandsWiring(t *testing.T) {
	type hit struct {
		method string
		path   string
		query  string
	}
	var hits []hit
	var bodies []map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, hit{r.Method, r.URL.Path, r.URL.RawQuery})
		if r.Body != nil && r.ContentLength != 0 {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			bodies = append(bodies, body)
		}
		_, _ = w.Write([]byte(`{}`))
	}
	client := newSessionTestClient(t, h, "fn")
	run := func(args ...string) int {
		var stdout, stderr strings.Builder
		return agentCLISession(args, client, &stdout, &stderr)
	}
	cases := [][]string{
		{"list", "--root", "mindfs", "--limit", "3"},
		{"get", "key1", "--root", "mindfs"},
		{"read", "key1", "--root", "mindfs", "--tail", "5", "--max-chars", "500"},
		{"create", "--root", "mindfs", "--agent", "claude", "--model", "sonnet"},
		{"fork", "key1", "--root", "mindfs", "--seq", "7"},
		{"compact", "key1", "--root", "mindfs"},
		{"archive", "key1", "--root", "mindfs"},
		{"delete", "key1", "--root", "mindfs"},
		{"repoint", "key1", "--root", "mindfs", "--target-path", "/tmp/wt"},
		{"diagnose", "key1", "--root", "mindfs"},
	}
	for _, args := range cases {
		if code := run(args...); code != exitOK {
			t.Errorf("%v exit=%d want 0", args, code)
		}
	}
	want := []hit{
		{http.MethodGet, "/local/api/agent/sessions", "root=mindfs"},
		{http.MethodGet, "/local/api/agent/sessions/key1", "root=mindfs"},
		{http.MethodGet, "/local/api/agent/sessions/key1/messages", "root=mindfs"},
		{http.MethodPost, "/local/api/agent/sessions", ""},
		{http.MethodPost, "/local/api/agent/sessions/fork", ""},
		{http.MethodPost, "/local/api/agent/sessions/key1/compact", "root=mindfs"},
		{http.MethodPost, "/local/api/agent/sessions/key1/archive", "root=mindfs"},
		{http.MethodDelete, "/local/api/agent/sessions/key1", "root=mindfs"},
		{http.MethodPost, "/local/api/agent/sessions/key1/repoint", ""},
		{http.MethodGet, "/local/api/agent/sessions/maintenance/diagnose", "root=mindfs"},
	}
	if len(hits) != len(want) {
		t.Fatalf("hits = %v", hits)
	}
	for i, w := range want {
		if hits[i].method != w.method || hits[i].path != w.path {
			t.Errorf("hit[%d] = %v, want %v", i, hits[i], w)
		}
		if w.query != "" && !strings.Contains(hits[i].query, w.query) {
			t.Errorf("hit[%d].query = %q, want contains %q", i, hits[i].query, w.query)
		}
		// --node 透传：每条请求都应带上目标节点。
		if !strings.Contains(hits[i].query, "node=fn") {
			t.Errorf("hit[%d].query = %q, want node=fn passthrough", i, hits[i].query)
		}
	}
	if !strings.Contains(hits[1].query, "root=mindfs") || !strings.Contains(hits[2].query, "tail=5") || !strings.Contains(hits[2].query, "max_chars=500") {
		t.Errorf("get/read query mismatch: %v %v", hits[1], hits[2])
	}
	if bodies[0]["root_id"] != "mindfs" || bodies[0]["agent"] != "claude" || bodies[0]["model"] != "sonnet" {
		t.Errorf("create body = %v", bodies[0])
	}
	if bodies[1]["session_key"] != "key1" || bodies[1]["seq"] != float64(7) || bodies[1]["root_id"] != "mindfs" {
		t.Errorf("fork body = %v", bodies[1])
	}
	if bodies[2]["archived"] != true {
		t.Errorf("archive body = %v", bodies[2])
	}
	if bodies[3]["root_id"] != "mindfs" || bodies[3]["target_path"] != "/tmp/wt" {
		t.Errorf("repoint body = %v", bodies[3])
	}
	if !strings.Contains(hits[9].query, "session=key1") {
		t.Errorf("diagnose query = %q", hits[9].query)
	}
	// 存量 legacy 入口不受影响。
	if _, _, handled := splitAgentCLIVerb([]string{"myroot", "-task", "12"}); handled {
		t.Error("legacy `<rootid> -task <n>` must stay unhandled by agent CLI")
	}
}

func TestAgentCLISessionMissingKeyOrRoot(t *testing.T) {
	cases := [][]string{
		{"get"},
		{"send", "key1", "hello"},
		{"create"},
		{"fork", "key1"},
	}
	for _, args := range cases {
		code, _, stderr := runSessionCLI(t, func(http.ResponseWriter, *http.Request) {
			t.Error("gateway must not be called on usage error")
		}, args...)
		if code != exitUsage {
			t.Errorf("%v exit=%d want %d", args, code, exitUsage)
		}
		if stderr == "" {
			t.Errorf("%v: usage error needs stderr guidance", args)
		}
	}
}

func TestAgentCLISessionArchiveUnarchive(t *testing.T) {
	var bodies []map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{}`))
	}
	if code, _, _ := runSessionCLI(t, h, "archive", "key1", "--root", "mindfs", "--unarchive"); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if bodies[0]["archived"] != false {
		t.Errorf("--unarchive body = %v", bodies[0])
	}
}

func TestAgentCLISendAsyncPrintsRequestID(t *testing.T) {
	var body map[string]any
	var path, method string
	h := func(w http.ResponseWriter, r *http.Request) {
		path, method = r.URL.Path, r.Method
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"root_id":"mindfs","session_key":"key1","request_id":"req-1","turn_seq":4,"queued":true,"hop_depth":1}`))
	}
	code, stdout, stderr := runSessionCLI(t, h, "send", "key1", "hello", "there", "--root", "mindfs")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	if method != http.MethodPost || path != "/local/api/agent/sessions/key1/messages" {
		t.Errorf("route = %s %s", method, path)
	}
	if body["root_id"] != "mindfs" || body["message"] != "hello there" {
		t.Errorf("body = %v", body)
	}
	sender, _ := body["sender"].(map[string]any)
	if sender == nil || sender["reply_mode"] != "async" {
		t.Errorf("sender = %v (default async)", body["sender"])
	}
	if !strings.Contains(stdout, "req-1") {
		t.Errorf("stdout = %q, want request_id", stdout)
	}
}

// 契约必含：--wait 跨两次 running 在第三次 completed 退 0；awaiting_user 退 13。
func TestCLISessionSendAndWaitMultiSlice(t *testing.T) {
	newServer := func(waitResponses []map[string]any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/messages"):
				_, _ = w.Write([]byte(`{"root_id":"mindfs","session_key":"key1","request_id":"req-1","turn_seq":4,"queued":true,"hop_depth":1}`))
			case strings.Contains(r.URL.Path, "/turns/req-1/wait"):
				if len(waitResponses) == 0 {
					// 多余调用：给终态让循环收敛，避免测试挂死。
					t.Error("unexpected extra wait call")
					_, _ = w.Write([]byte(`{"status":"failed","error_message":"unexpected extra wait call"}`))
					return
				}
				if r.URL.Query().Get("root") != "mindfs" {
					t.Errorf("wait query missing root: %q", r.URL.RawQuery)
				}
				if got := r.URL.Query().Get("timeout"); got != "20s" {
					t.Errorf("wait slice timeout = %q, want 20s", got)
				}
				resp := waitResponses[0]
				waitResponses = waitResponses[1:]
				_ = json.NewEncoder(w).Encode(resp)
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}
	}
	run := func(h http.HandlerFunc, extra ...string) (int, string, string) {
		return runSessionCLI(t, h, append([]string{"send", "key1", "go", "--root", "mindfs", "--wait"}, extra...)...)
	}
	// 多片：running → running → completed，退 0 并打印 reply_text。
	code, stdout, _ := run(newServer([]map[string]any{
		{"status": "running"},
		{"status": "running"},
		{"status": "completed", "reply_text": "finally"},
	}))
	if code != 0 || !strings.Contains(stdout, "finally") {
		t.Errorf("multi-slice exit=%d stdout=%q", code, stdout)
	}
	// awaiting_user 退 13，stderr 带 question_summary。
	code, _, stderr := run(newServer([]map[string]any{
		{"status": "awaiting_user", "question_summary": "which repo?"},
	}))
	if code != exitDenied || !strings.Contains(stderr, "which repo?") {
		t.Errorf("awaiting_user exit=%d stderr=%q", code, stderr)
	}
}

func TestAgentCLISendWaitStatusExits(t *testing.T) {
	cases := []struct {
		resp       map[string]any
		wantExit   int
		wantStdout string
		wantStderr string
	}{
		{map[string]any{"status": "completed", "reply_text": "the answer"}, 0, "the answer", ""},
		{map[string]any{"status": "failed", "error_message": "boom"}, 1, "", "boom"},
		{map[string]any{"status": "cancelled", "error_message": "stopped"}, 1, "", "stopped"},
		{map[string]any{"status": "awaiting_user", "question_summary": "which repo?"}, 13, "", "which repo?"},
	}
	for _, tc := range cases {
		h := func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/wait") {
				_ = json.NewEncoder(w).Encode(tc.resp)
				return
			}
			_, _ = w.Write([]byte(`{"root_id":"mindfs","session_key":"key1","request_id":"req-1","turn_seq":1,"queued":true,"hop_depth":1}`))
		}
		code, stdout, stderr := runSessionCLI(t, h, "send", "key1", "go", "--root", "mindfs", "--wait")
		if code != tc.wantExit {
			t.Errorf("%v exit=%d want %d (stderr=%q)", tc.resp, code, tc.wantExit, stderr)
		}
		if tc.wantStdout != "" && !strings.Contains(stdout, tc.wantStdout) {
			t.Errorf("stdout = %q, want contains %q", stdout, tc.wantStdout)
		}
		if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
			t.Errorf("stderr = %q, want contains %q", stderr, tc.wantStderr)
		}
	}
}

// 契约必含：409 target_is_task_session 退 1，stderr 指向 mindfs task message。
func TestCLISessionSendTaskTargetPrintsRedirectHint(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"target session is bound to a mindfs task; use mindfs task message instead","code":"target_is_task_session","task_id":"task_1","hint":"mindfs task message"}`))
	}
	code, _, stderr := runSessionCLI(t, h, "send", "key1", "hi", "--root", "mindfs")
	if code != 1 {
		t.Errorf("exit=%d want 1", code)
	}
	if !strings.Contains(stderr, "mindfs task message") {
		t.Errorf("stderr must point at task message channel: %q", stderr)
	}
}

func TestAgentCLISendWaitBudgetExhausted(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			_, _ = w.Write([]byte(`{"status":"running"}`))
			return
		}
		_, _ = w.Write([]byte(`{"root_id":"mindfs","session_key":"key1","request_id":"req-1","turn_seq":1,"queued":true,"hop_depth":1}`))
	}
	code, _, stderr := runSessionCLI(t, h, "send", "key1", "go", "--root", "mindfs", "--wait", "--timeout", "30ms")
	if code != exitDenied {
		t.Errorf("exit=%d want 13 (budget exhausted), stderr=%q", code, stderr)
	}
}

func TestAgentCLISendWaitTimeoutFlagBounds(t *testing.T) {
	for _, bad := range []string{"31m", "0s", "notaduration", "-5m"} {
		code, _, _ := runSessionCLI(t, func(http.ResponseWriter, *http.Request) {
			t.Error("gateway must not be called on usage error")
		}, "send", "key1", "go", "--root", "mindfs", "--wait", "--timeout", bad)
		if code != exitUsage {
			t.Errorf("--timeout %q exit=%d want %d", bad, code, exitUsage)
		}
	}
}

func TestAgentCLISendWaitInterruptStopsLoop(t *testing.T) {
	var calls int
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"status":"running"}`))
	}, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr strings.Builder
	code := waitSessionTurn(ctx, client, "key1", "req-1", "mindfs", "", time.Minute, false, &stdout, &stderr)
	if code != 130 {
		t.Errorf("exit=%d want 130 (SIGINT/SIGTERM convention)", code)
	}
	if calls != 0 {
		t.Errorf("interrupted wait must not issue requests, calls=%d", calls)
	}
}

func TestAgentCLIEntryDispatchesSession(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	var stdout, stderr strings.Builder
	handled, err := runAgentCLICommandWithStreams([]string{"session", "list"}, &stdout, &stderr, srv.URL, "ltok", "", false)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v stderr=%s", handled, err, stderr.String())
	}
	if path != "/local/api/agent/sessions" {
		t.Errorf("path = %q", path)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &decoded); err != nil {
		t.Fatalf("session list stdout is not valid JSON (got %q): %v", stdout.String(), err)
	}
}

func TestCLISessionListLimitAndWaitSubcommandNodeErrorAndMidSliceCancel(t *testing.T) {
	// 1) session list --limit 3 must forward limit=3 and print valid JSON.
	var listQuery string
	code, stdout, stderr := runSessionCLI(t, func(w http.ResponseWriter, r *http.Request) {
		listQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"items":[]}`))
	}, "list", "--root", "mindfs", "--limit", "3")
	if code != exitOK {
		t.Fatalf("list exit=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(listQuery, "limit=3") {
		t.Fatalf("list query = %q, want limit=3", listQuery)
	}
	if strings.HasPrefix(strings.TrimSpace(stdout), "[123 ") {
		t.Fatalf("list printed raw byte slice: %q", stdout)
	}

	// 2) --node passed after `send` must reach BOTH /messages and /turns/{id}/wait,
	// and TurnWaitOutcome's real JSON field `error` must be printed on failure.
	var waitQuery string
	code, _, stderr = runSessionCLI(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			waitQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"status":"failed","error":"upstream boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"root_id":"mindfs","session_key":"key1","request_id":"req-9","turn_seq":1,"queued":false,"hop_depth":1}`))
	}, "send", "key1", "hi", "--root", "mindfs", "--node", "fn", "--wait")
	if code != exitRuntime {
		t.Fatalf("failed wait exit=%d want 1 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(waitQuery, "node=fn") {
		t.Fatalf("wait query = %q, want node=fn propagated from subcommand flag", waitQuery)
	}
	if !strings.Contains(stderr, "upstream boom") {
		t.Fatalf("stderr = %q, want server `error` field 'upstream boom'", stderr)
	}

	// 3) Canceling ctx mid-slice while the HTTP wait request is in-flight exits 130.
	started := make(chan struct{})
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}, "fn")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	var outBuf, errBuf strings.Builder
	code = waitSessionTurn(ctx, client, "key1", "req-9", "mindfs", "fn", time.Minute, false, &outBuf, &errBuf)
	if code != 130 {
		t.Fatalf("mid-slice cancel exit=%d want 130 (stderr=%q)", code, errBuf.String())
	}
}
