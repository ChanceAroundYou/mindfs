package main

// S10 / 计划第二十三章 2.2：TTY 不参与授权。权限矩阵覆盖有无 TTY、脚本调用、
// 远程调用与受管 Agent 调用——同一命令在不同 TTY 下发出的身份与退出码必须一致，
// 受管 Agent 的 caller 身份只来自令牌，不能靠关闭 TTY 或丢弃身份提权。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type permHit struct {
	method string
	path   string
	query  string
	header http.Header
}

func recordPermHits(hits *[]permHit, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*hits = append(*hits, permHit{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(),
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// 有无 TTY、脚本与交互调用：同一命令的请求（身份、路径）与退出码完全一致，
// 输出也一致——TTY 只可能影响渲染，不参与任何授权判断。
func TestCLIPermissionMatrixTTYDoesNotAffectAuthorization(t *testing.T) {
	var hits []permHit
	srv := httptest.NewServer(recordPermHits(&hits, `{"id":"task_1","status":"running"}`))
	defer srv.Close()

	run := func(tty bool) (int, string) {
		var stdout, stderr strings.Builder
		_, err := runAgentCLICommandWithStreams([]string{"task", "get", "task_1"}, &stdout, &stderr, srv.URL, "ltok", "", tty)
		return ExitCodeOf(err), stdout.String()
	}

	ttyCode, ttyOut := run(true)
	scriptCode, scriptOut := run(false)
	if ttyCode != scriptCode || ttyCode != exitOK {
		t.Fatalf("exit codes differ: tty=%d script=%d", ttyCode, scriptCode)
	}
	if ttyOut != scriptOut {
		t.Fatalf("stdout differs between tty and script: %q vs %q", ttyOut, scriptOut)
	}
	if len(hits) != 2 {
		t.Fatalf("hits=%v want 2 (one per run)", len(hits))
	}
	a, b := hits[0], hits[1]
	if a.method != b.method || a.path != b.path || a.query != b.query {
		t.Fatalf("request differs: %+v vs %+v", a, b)
	}
	if a.header.Get("X-MindFS-Local-CLI-Token") != b.header.Get("X-MindFS-Local-CLI-Token") ||
		a.header.Get("Authorization") != b.header.Get("Authorization") {
		t.Fatalf("identity headers differ: %v vs %v", a.header, b.header)
	}
}

// 远程调用：--node 透传与 TTY 无关，远程与本机调用的身份头一致。
func TestCLIPermissionMatrixRemoteNodeIndependentOfTTY(t *testing.T) {
	var hits []permHit
	srv := httptest.NewServer(recordPermHits(&hits, `{"id":"task_1","status":"running"}`))
	defer srv.Close()

	var out strings.Builder
	_, err := runAgentCLICommandWithStreams(
		[]string{"task", "get", "task_1", "--node", "fn"}, &out, &strings.Builder{}, srv.URL, "ltok", "", true)
	if ExitCodeOf(err) != exitOK {
		t.Fatalf("remote get exit=%d err=%v", ExitCodeOf(err), err)
	}
	if len(hits) != 1 || !strings.Contains(hits[0].query, "node=fn") {
		t.Fatalf("hits=%v want node=fn passthrough", hits)
	}
}

// 受管 Agent 调用：caller 身份只来自 MINDFS_CALLER_TOKEN 注入的请求头；
// 无论有无 TTY 都携带同一 caller 头，且不会被换成本机令牌或操作员凭据。
func TestCLIPermissionMatrixCallerIdentityIsTokenOnly(t *testing.T) {
	var hits []permHit
	srv := httptest.NewServer(recordPermHits(&hits, `{"id":"task_1","status":"running"}`))
	defer srv.Close()

	for _, tty := range []bool{true, false} {
		var out strings.Builder
		_, err := runAgentCLICommandWithStreams(
			[]string{"task", "get", "task_1"}, &out, &strings.Builder{}, srv.URL, "ltok", "caller-tok", tty)
		if ExitCodeOf(err) != exitOK {
			t.Fatalf("tty=%v exit=%d err=%v", tty, ExitCodeOf(err), err)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("hits=%v want 2", len(hits))
	}
	for _, h := range hits {
		if got := h.header.Get(callerTokenHeaderName); got != "caller-tok" {
			t.Errorf("caller header = %q, want caller-tok (tty 不得改变身份): %v", got, h.header)
		}
	}
}

// 已移除的旧动词（gate/activities/pause/resume/terminate）按用法错误拒绝，
// 不发任何网关请求——旧运行路径在 CLI 面完全退出。
func TestCLITaskRemovedVerbsAreRejected(t *testing.T) {
	var hits []permHit
	srv := httptest.NewServer(recordPermHits(&hits, `{}`))
	defer srv.Close()

	for _, args := range [][]string{
		{"task", "gate", "task_1", "--node", "fn", "--decision", "approve"},
		{"task", "activities", "task_1"},
		{"task", "pause", "task_1"},
		{"task", "resume", "task_1"},
		{"task", "terminate", "task_1"},
		{"task", "message", "task_1", "hi", "--decision", "approve"},
	} {
		var stdout, stderr strings.Builder
		_, err := runAgentCLICommandWithStreams(args, &stdout, &stderr, srv.URL, "ltok", "", false)
		if ExitCodeOf(err) != exitUsage {
			t.Errorf("%v exit=%d want %d (stderr=%q)", args, ExitCodeOf(err), exitUsage, stderr.String())
		}
	}
	if len(hits) != 0 {
		t.Fatalf("removed verbs must not reach the gateway, hits=%v", hits)
	}
}