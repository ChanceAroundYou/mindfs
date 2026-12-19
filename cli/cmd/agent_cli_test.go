package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dispatch 是本地校验入口：用法错误必须在构造 gateway client 之前返回退出码 2，
// 即使 --addr 指向一个不可达端口也不能变成连接错误。
func TestDispatchVerbRejectsUsageBeforeDaemonClient(t *testing.T) {
	var stdout, stderr bytes.Buffer
	handled, err := runAgentCLICommandWithStreams([]string{"dispatch", "claude", "haiku"}, &stdout, &stderr, "127.0.0.1:1", "", "", false)
	if !handled {
		t.Fatal("dispatch must be handled by the agent CLI")
	}
	if code := ExitCodeOf(err); code != 2 {
		t.Fatalf("exit=%d want 2 (err=%v stderr=%s)", code, err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Usage: mindfs dispatch") {
		t.Fatalf("stderr=%q missing dispatch usage", stderr.String())
	}
}

// 新 CLI verb 必须全部路由到 runAgentCLICommand，且不得吞掉存量入口：
// 位置参数 <rootid>、legacy `<rootid> -task <n>`、-status、profile 都必须保持未处理。
func TestCoreSubcommandsDispatchWithoutBreakingLegacyFlags(t *testing.T) {
	isTTY := false
	for _, args := range [][]string{
		{"whoami"},
		{"nodes"},
		{"node", "list"},
		{"roots"},
		{"root", "list"},
		{"skill", "list"},
		{"skill", "show", "mindfs-core"},
		{"status"},
		{"dispatch", "claude", "haiku", "hi"},
	} {
		verb, rest, handled := splitAgentCLIVerb(args)
		if !handled {
			t.Fatalf("%v: splitAgentCLIVerb handled=false", args)
		}
		if verb == "" {
			t.Fatalf("%v: empty verb", args)
		}
		_ = rest
	}

	for name, args := range map[string][]string{
		"positional root":   {"myroot"},
		"legacy -task":      {"myroot", "-task", "12"},
		"status flag":       {"-status"},
		"profile status":    {"profile", "status"},
		"agent-config-sync": {"agents-config-sync"},
		"unknown verb":      {"bogusverb"},
		"empty args":        {},
	} {
		_, _, handled := splitAgentCLIVerb(args)
		if handled {
			t.Fatalf("%s %v: handled=true, want false (must fall through to legacy)", name, args)
		}
	}
	// 域命令下的未知叶子由命令层打用法并退 2（splitAgentCLIVerb 仍认域）。
	for _, args := range [][]string{{"skill", "bogus"}, {"node", "bogus"}, {"root", "bogus"}} {
		_, _, handled := splitAgentCLIVerb(args)
		if !handled {
			t.Fatalf("%v: domain verb must be handled so the command can print usage", args)
		}
	}
	_ = isTTY
}

// 退出码映射：见设计 5.4。401（caller token 过期）→ 1 附续期提示；
// 网关 action_status 枚举映射到 10/11/12/13；其余 HTTP 错误 → 1。
func TestCLIExitCodeMapping(t *testing.T) {
	newServer := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
	}
	runCase := func(t *testing.T, srv *httptest.Server, wantExit int, wantHint string) {
		t.Helper()
		c := agentCLIClient{baseURL: srv.URL, localToken: "ltok", http: &http.Client{Timeout: 5 * time.Second}}
		var out any
		_, err := c.Do(context.Background(), http.MethodGet, "/local/api/agent/whoami", nil, &out)
		gotExit := exitCodeForError(err)
		if gotExit != wantExit {
			t.Fatalf("exit = %d, want %d (err=%v body=%q)", gotExit, wantExit, err, mustJSON(out))
		}
		if wantHint != "" {
			got := ""
			if err != nil {
				got = err.Error()
			}
			if !strings.Contains(got, wantHint) && !strings.Contains(string(mustJSON(out)), wantHint) {
				t.Fatalf("hint %q not found in err=%q out=%s", wantHint, got, mustJSON(out))
			}
		}
	}

	t.Run("401 expired token exits 1 with hint", func(t *testing.T) {
		srv := newServer(http.StatusUnauthorized, `{"error":"caller_token_expired"}`)
		defer srv.Close()
		runCase(t, srv, 1, "caller_token_expired")
	})
	for _, tc := range []struct {
		action string
		want   int
	}{
		{"warn_confirm", 10},
		{"escalated", 11},
		{"pending_approval", 12},
		{"rejected", 13},
		{"fail_closed", 13},
		{"timeout", 13},
	} {
		t.Run("action_status="+tc.action, func(t *testing.T) {
			body := `{"action_status":"` + tc.action + `","approval_id":"ap-1","event_id":"ev-1"}`
			srv := newServer(http.StatusOK, body)
			defer srv.Close()
			runCase(t, srv, tc.want, "")
		})
	}
	t.Run("plain 500 exits 1", func(t *testing.T) {
		srv := newServer(http.StatusInternalServerError, `{"error":"boom"}`)
		defer srv.Close()
		runCase(t, srv, 1, "boom")
	})
	t.Run("plain 200 exits 0", func(t *testing.T) {
		srv := newServer(http.StatusOK, `{"node_name":"home","role":"chat"}`)
		defer srv.Close()
		runCase(t, srv, 0, "")
	})
}

// 端到端核心命令：假网关验证路径、请求头与 stdout 契约。
func TestCoreCommandsEndToEnd(t *testing.T) {
	var gotPaths []string
	var gotCallerToken, gotCLIHeader, gotTTY string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.Method+" "+r.URL.Path)
		gotCallerToken = r.Header.Get("X-MindFS-Caller-Token")
		gotCLIHeader = r.Header.Get(localCLIHeaderName)
		gotTTY = r.Header.Get("X-MindFS-CLI-TTY")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/local/api/agent/whoami":
			_, _ = io.WriteString(w, `{"user_id":"u1","node_name":"home","root_id":"mindfs","session_key":"s1","role":"chat"}`)
		case "/local/api/agent/status":
			_, _ = io.WriteString(w, `{"role":"controller","version":"v9","addr":"127.0.0.1:7331"}`)
		case "/local/api/agent/nodes":
			_, _ = io.WriteString(w, `[{"id":"n1","name":"home","role":"controller","remote":false},{"id":"n2","name":"pc-wsl","role":"worker","remote":true}]`)
		case "/local/api/agent/roots":
			_, _ = io.WriteString(w, `[{"id":"mindfs","name":"mindfs","root_path":"/repos/mindfs"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		}
	}))
	defer srv.Close()

	node := srv.URL
	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"whoami"}, &stdout, &stderr, node, "localtok", "callertok", false)
	if err != nil {
		t.Fatalf("whoami err=%v stderr=%q stdout=%q", err, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), `"node_name":"home"`) {
		t.Fatalf("whoami stdout=%q", stdout.String())
	}
	if gotCallerToken != "callertok" || gotCLIHeader != "" || gotTTY != "" {
		t.Fatalf("headers caller=%q cli=%q tty=%q (local CLI token header removed)", gotCallerToken, gotCLIHeader, gotTTY)
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"node", "list"}, &stdout, &stderr, node, "localtok", "", true)
	if err != nil {
		t.Fatalf("node list err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "pc-wsl") {
		t.Fatalf("node list stdout=%q", stdout.String())
	}
	if gotTTY != "" {
		t.Fatalf("unexpected TTY header = %q", gotTTY)
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"root", "list"}, &stdout, &stderr, node, "localtok", "", false)
	if err != nil {
		t.Fatalf("root list err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "/repos/mindfs") {
		t.Fatalf("root list stdout=%q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"status"}, &stdout, &stderr, node, "localtok", "", false)
	if err != nil {
		t.Fatalf("status err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"version":"v9"`) {
		t.Fatalf("status stdout=%q", stdout.String())
	}
	_ = gotPaths
}

// skill 子命令纯本地（内嵌内容），不依赖守护进程。
func TestSkillSubcommandsLocal(t *testing.T) {
	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"skill", "list"}, &stdout, &stderr, "", "", "", false)
	if err != nil {
		t.Fatalf("skill list err=%v stderr=%q", err, stderr.String())
	}
	for _, name := range []string{"mindfs-core"} {
		if !strings.Contains(stdout.String(), name) {
			t.Fatalf("skill list missing %s: %q", name, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"skill", "show", "mindfs-core"}, &stdout, &stderr, "", "", "", false)
	if err != nil {
		t.Fatalf("skill show err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "name: mindfs-core") {
		t.Fatalf("skill show stdout missing frontmatter: %q", stdout.String()[:120])
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"skill", "show", "nope"}, &stdout, &stderr, "", "", "", false)
	if ExitCodeOf(err) != 2 {
		t.Fatalf("skill show unknown exit=%d, want 2; stdout=%q stderr=%q", ExitCodeOf(err), stdout.String(), stderr.String())
	}
}

// handleCLICommands 的接线由 splitAgentCLIVerb 的兼容红线钉住：新 verb 全部 handled，
// 存量入口全部不 handled。entry 侧的 os.Exit 语义不在本测试重复。
func TestHandleCLICommandsPlumbsAgentVerbs(t *testing.T) {
	for _, args := range [][]string{{"whoami"}, {"skill", "list"}, {"node", "list"}} {
		verb, _, handled := splitAgentCLIVerb(args)
		if !handled {
			t.Fatalf("%v not handled, verb=%q", args, verb)
		}
	}
	for _, args := range [][]string{{"profile", "status"}, {"myroot", "-task", "12"}, {"-status"}} {
		if _, _, handled := splitAgentCLIVerb(args); handled {
			t.Fatalf("%v must not be handled by agent CLI", args)
		}
	}
	_ = os.Args
	_ = filepath.Join
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestOperatorStdinOnlyLocal(t *testing.T) {
	t.Setenv("MINDFS_CALLER_TOKEN", "")
	secret := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, pass, ok := r.BasicAuth()
		if !ok || name != "admin" || pass != secret {
			t.Error("missing operator authentication")
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	for _, tty := range []bool{false, true} {
		g, _, err := extractAgentCLIGlobals([]string{"--operator-stdin", "admin", "whoami"})
		if err != nil {
			t.Fatal(err)
		}
		c, err := newAgentCLIClient(srv.URL, "", "", tty, g)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.readOperator(g.operator, strings.NewReader(secret+"\n")); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do(context.Background(), http.MethodGet, "/whoami", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*agentCLIClient{{baseURL: "https://example.invalid"}, {baseURL: srv.URL, directAddr: true}, {baseURL: srv.URL, callerToken: rand.Text()}} {
		if c.readOperator("admin", strings.NewReader(secret)) == nil {
			t.Fatal("unsafe operator target accepted")
		}
	}
}

func TestOperatorStdinNeverBecomesDispatchPrompt(t *testing.T) {
	var stderr bytes.Buffer
	code, _ := agentCLIDispatch([]string{"--operator-stdin", "admin", "dispatch"}, io.Discard, &stderr, "", "", "", false)
	if code != 2 || !strings.Contains(stderr.String(), "--operator-stdin") {
		t.Fatalf("operator input reached dispatch parser: exit %d", code)
	}
}

func TestOperatorFlagCannotSilentlyLoseIdentity(t *testing.T) {
	for _, args := range [][]string{{"--operator-stdin=", "dispatch"}, {"--operator-stdin", "", "dispatch"}, {"--operator-stdin=a", "--operator-stdin=b", "dispatch"}, {"--operator-stdin=a", "--caller-token=", "whoami"}} {
		if _, _, err := extractAgentCLIGlobals(args); err == nil {
			t.Errorf("accepted ambiguous operator flags %q", args)
		}
	}
}
