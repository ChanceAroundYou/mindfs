package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M3 Task 11（Scope: G-WQ）：mindfs task / workflow / schedule 子命令是
// /local/api/agent/{tasks,workflows,schedules} 网关的薄客户端；治理退出码
// 10/11/12/13 由网关 action_status 映射。契约锁定见 M3 接口文档 §2.4/§3/§4。

type kanbanHit struct {
	method string
	path   string
	query  string
	body   map[string]any
}

func recordKanbanHits(hits *[]kanbanHit, status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := kanbanHit{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery}
		if r.Body != nil && r.ContentLength != 0 {
			_ = json.NewDecoder(r.Body).Decode(&h.body)
		}
		*hits = append(*hits, h)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestCLITaskWarnConfirmAndEscalateExitCodes(t *testing.T) {
	// 1) worker message 缺确认：网关 409 warn_confirm → 退 10 并打印重试指引。
	var hits []kanbanHit
	h := recordKanbanHits(&hits, http.StatusConflict,
		`{"action_status":"warn_confirm","code":"worker_confirm_required","action_kind":"task.message","message":"retry with --confirm --reason <why>"}`)
	{
		var code int
		var stdout, errBuf strings.Builder
		client := newSessionTestClient(t, h, "")
		code = agentCLITask([]string{"message", "task_1", "hello", "--root", "mindfs"}, client, &stdout, &errBuf)
		if code != exitWorkerConfirm {
			t.Errorf("message without confirm exit=%d want %d", code, exitWorkerConfirm)
		}
		if !strings.Contains(errBuf.String(), "--confirm") {
			t.Errorf("warn_confirm must print retry guidance, stderr=%q", errBuf.String())
		}
		if len(hits) != 1 || hits[0].path != "/local/api/agent/tasks/task_1/activities" {
			t.Fatalf("hits=%v", hits)
		}
		if hits[0].body["body"] != "hello" || hits[0].body["root_id"] != "mindfs" {
			t.Errorf("message body=%v", hits[0].body)
		}
		if strings.Contains(hits[0].query, "confirm=1") {
			t.Errorf("unconfirmed request must not carry confirm=1: %q", hits[0].query)
		}
	}

	// 2) 带 --confirm --reason：查询串自动附带 confirm=1 / reason，退 0。
	hits = nil
	h = recordKanbanHits(&hits, http.StatusOK, `{}`)
	{
		var stdout, errBuf strings.Builder
		client := newSessionTestClient(t, h, "")
		var code int
		code = agentCLITask([]string{"message", "task_1", "sync up", "--root", "mindfs", "--confirm", "--reason", "sync"}, client, &stdout, &errBuf)
		if code != exitOK {
			t.Errorf("confirmed message exit=%d want 0 (stderr=%q)", code, errBuf.String())
		}
		if !strings.Contains(hits[0].query, "confirm=1") || !strings.Contains(hits[0].query, "reason=sync") {
			t.Errorf("confirmed query=%q want confirm=1 and reason=sync", hits[0].query)
		}
	}

	// 3) task escalate：网关 202 escalated → 退 11，打印 event_id 与 fire-and-yield 提醒。
	hits = nil
	h = recordKanbanHits(&hits, http.StatusAccepted,
		`{"action_status":"escalated","event_id":"revt_9","task_id":"task_1","requested_action":"skip_node","yield_required":true,"message":"escalated to task router"}`)
	{
		var stdout, errBuf strings.Builder
		client := newSessionTestClient(t, h, "")
		var code int
		code = agentCLITask([]string{"escalate", "task_1", "--action", "skip_node", "--reason", "blocked"}, client, &stdout, &errBuf)
		if code != exitEscalated {
			t.Errorf("escalate exit=%d want %d", code, exitEscalated)
		}
		out := stdout.String() + errBuf.String()
		if !strings.Contains(out, "revt_9") {
			t.Errorf("escalated output must carry event_id: %q", out)
		}
		if !strings.Contains(out, "fire-and-yield") {
			t.Errorf("escalated output must remind fire-and-yield: %q", out)
		}
		if len(hits) != 1 || hits[0].path != "/local/api/agent/tasks/task_1/escalate" {
			t.Fatalf("hits=%v", hits)
		}
		if hits[0].body["action"] != "skip_node" || hits[0].body["reason"] != "blocked" {
			t.Errorf("escalate body=%v", hits[0].body)
		}
	}

	// 4) escalate 缺 --action / 非法 --target JSON → 用法错误退 2。
	for _, args := range [][]string{
		{"escalate", "task_1", "--reason", "why"},
		{"escalate", "task_1", "--action", "skip_node"},
		{"escalate", "task_1", "--action", "skip_node", "--reason", "why", "--target", "{not json"},
	} {
		var stdout, errBuf strings.Builder
		client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{}`), "")
		if code := agentCLITask(args, client, &stdout, &errBuf); code != exitUsage {
			t.Errorf("%v exit=%d want %d", args, code, exitUsage)
		}
	}
}

func TestCLITaskSubcommandWiring(t *testing.T) {
	var hits []kanbanHit
	h := recordKanbanHits(&hits, http.StatusOK, `{"items":[]}`)
	run := func(args ...string) int {
		var stdout, stderr strings.Builder
		client := newSessionTestClient(t, h, "fn")
		return agentCLITask(args, client, &stdout, &stderr)
	}
	cases := [][]string{
		{"list", "--root", "mindfs", "--status", "running", "--limit", "5"},
		{"get", "task_1", "--root", "mindfs"},
		{"overview", "--root", "mindfs"},
		{"create", "fix", "the", "bug", "--name", "fix-bug", "--worktree", "--root", "mindfs"},
		{"start", "task_1", "--root", "mindfs", "--reason", "go"},
		{"pause", "task_1", "--root", "mindfs"},
		{"resume", "task_1", "--root", "mindfs"},
		{"complete", "task_1", "--root", "mindfs"},
		{"cancel", "task_1", "--root", "mindfs"},
		{"terminate", "task_1", "--root", "mindfs"},
		{"delete", "task_1", "--root", "mindfs"},
		{"activities", "task_1", "--root", "mindfs"},
		{"decisions", "task_1", "--root", "mindfs"},
		{"router-transcript", "task_1", "--root", "mindfs"},
	}
	for _, args := range cases {
		if code := run(args...); code != exitOK {
			t.Errorf("%v exit=%d want 0", args, code)
		}
	}
	if len(hits) != len(cases) {
		t.Fatalf("hits=%d want %d", len(hits), len(cases))
	}
	want := []kanbanHit{
		{"GET", "/local/api/agent/tasks", "root=mindfs", nil},
		{"GET", "/local/api/agent/tasks/task_1", "root=mindfs", nil},
		{"GET", "/local/api/agent/tasks/overview", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks", "", nil},
		{"POST", "/local/api/agent/tasks/task_1/start", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks/task_1/pause", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks/task_1/resume", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks/task_1/complete", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks/task_1/cancel", "root=mindfs", nil},
		{"POST", "/local/api/agent/tasks/task_1/terminate", "root=mindfs", nil},
		{"DELETE", "/local/api/agent/tasks/task_1", "root=mindfs", nil},
		{"GET", "/local/api/agent/tasks/task_1/activities", "root=mindfs", nil},
		{"GET", "/local/api/agent/tasks/task_1/router-decisions", "root=mindfs", nil},
		{"GET", "/local/api/agent/tasks/task_1/router-session/transcript", "root=mindfs", nil},
	}
	for i, w := range want {
		got := hits[i]
		if got.method != w.method || got.path != w.path {
			t.Errorf("hit[%d] = %v, want %v", i, got, w)
		}
		if !strings.Contains(got.query, "node=fn") {
			t.Errorf("hit[%d].query=%q want node=fn passthrough", i, got.query)
		}
		// verbs 的 root 走请求体（{"root_id",...}），其余走 query。
		if i >= 4 && i <= 9 {
			if got.body["root_id"] != "mindfs" {
				t.Errorf("hit[%d].body=%v want root_id=mindfs", i, got.body)
			}
			continue
		}
		if w.path != "/local/api/agent/tasks" && !strings.Contains(got.query, "root=mindfs") {
			t.Errorf("hit[%d].query=%q want root=mindfs", i, got.query)
		}
	}
	if !strings.Contains(hits[0].query, "status=running") || !strings.Contains(hits[0].query, "limit=5") {
		t.Errorf("list query=%q", hits[0].query)
	}
	if hits[3].body["input"] != "fix the bug" || hits[3].body["name"] != "fix-bug" || hits[3].body["create_worktree"] != true {
		t.Errorf("create body=%v", hits[3].body)
	}
	if hits[4].body["reason"] != "go" {
		t.Errorf("start body=%v", hits[4].body)
	}
}

func TestCLIWorkflowPatchValidateDryRunAndPublish(t *testing.T) {
	// patch-validate 从 --file 读 JSON 并原样转发。
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	patchJSON := `{"add_node":{"id":"verify","kind":"run"}}`
	if err := os.WriteFile(patchFile, []byte(patchJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	var hits []kanbanHit
	h := recordKanbanHits(&hits, http.StatusOK, `{"valid":true}`)
	client := newSessionTestClient(t, h, "")
	run := func(args ...string) int {
		var stdout, stderr strings.Builder
		return agentCLIWorkflow(args, client, &stdout, &stderr)
	}
	if code := run("patch-validate", "wf1", "--file", patchFile); code != exitOK {
		t.Fatalf("patch-validate exit=%d", code)
	}
	if hits[0].path != "/local/api/agent/workflows/wf1/patch/validate" {
		t.Fatalf("hit[0]=%v", hits[0])
	}
	if _, ok := hits[0].body["add_node"]; !ok {
		t.Errorf("patch body=%v want add_node forwarded", hits[0].body)
	}

	// --file - 从 stdin 读（workflowStdin 注入）。
	hits = nil
	origStdin := workflowStdin
	workflowStdin = strings.NewReader(patchJSON)
	t.Cleanup(func() { workflowStdin = origStdin })
	if code := run("patch-apply", "wf1", "--file", "-"); code != exitOK {
		t.Fatalf("patch-apply stdin exit=%d", code)
	}
	if hits[0].path != "/local/api/agent/workflows/wf1/patch/apply" {
		t.Fatalf("hit=%v", hits[0])
	}

	// dry-run --file -（stdin 是一次性的，重新注入）
	hits = nil
	workflowStdin = strings.NewReader(`{"node_id":"n1","inputs":{}}`)
	if code := run("dry-run", "--file", "-"); code != exitOK {
		t.Fatalf("dry-run exit=%d", code)
	}
	if hits[0].path != "/local/api/agent/workflows/dry-run" {
		t.Fatalf("hit=%v", hits[0])
	}

	// publish --scope project --revision 3。
	hits = nil
	if code := run("publish", "wf1", "--scope", "project", "--revision", "3"); code != exitOK {
		t.Fatalf("publish exit=%d", code)
	}
	if hits[0].path != "/local/api/agent/workflows/wf1/publish" ||
		hits[0].body["confirmed_revision"] != "3" || hits[0].body["scope"] != "project" {
		t.Errorf("publish hit=%v", hits[0])
	}

	// L3 pending_approval → 退 12 并打印 approval_id。
	hits = nil
	h2 := recordKanbanHits(&hits, http.StatusAccepted,
		`{"action_status":"pending_approval","approval_id":"appr_7","action_kind":"workflow.publish_global"}`)
	{
		var stdout, stderr strings.Builder
		l3Client := newSessionTestClient(t, h2, "")
		code := agentCLIWorkflow([]string{"publish", "wf1", "--scope", "global"}, l3Client, &stdout, &stderr)
		if code != exitApprovalPend {
			t.Errorf("publish global exit=%d want %d", code, exitApprovalPend)
		}
		if !strings.Contains(stdout.String()+stderr.String(), "appr_7") {
			t.Errorf("pending_approval output must carry approval_id")
		}
	}

	// 其余路由：list/get/available/proposals/create。
	hits = nil
	for _, args := range [][]string{
		{"list"},
		{"get", "wf1"},
		{"available", "--input", "build"},
		{"proposals", "wf1"},
		{"create", "wf1", "--file", patchFile, "--root", "mindfs"},
	} {
		if code := run(args...); code != exitOK {
			t.Errorf("%v exit=%d", args, code)
		}
	}
	wantPaths := []string{
		"/local/api/agent/workflows",
		"/local/api/agent/workflows/wf1",
		"/local/api/agent/workflows/available",
		"/local/api/agent/workflows/wf1/publish-proposals",
		"/local/api/agent/workflows",
	}
	for i, p := range wantPaths {
		if hits[i].path != p {
			t.Errorf("hit[%d].path=%q want %q", i, hits[i].path, p)
		}
	}
	if !strings.Contains(hits[2].query, "user_input=build") {
		t.Errorf("available query=%q", hits[2].query)
	}
	if hits[4].body["workflow_id"] != "wf1" {
		t.Errorf("create body=%v", hits[4].body)
	}

	// --file 指向不存在的文件 → 用法错误退 2，不打网关。
	{
		var stdout, stderr strings.Builder
		dead := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("gateway must not be called on usage error")
		}, "")
		if code := agentCLIWorkflow([]string{"create", "wf1", "--file", "/nonexistent/wf.json"}, dead, &stdout, &stderr); code != exitUsage {
			t.Errorf("missing file exit=%d want %d", code, exitUsage)
		}
	}
}

func TestCLIWorkflowReplace(t *testing.T) {
	// replace 是 CAS 整图替换：PUT /workflows/{id}，body 带 base_revision + graph。
	graphFile := filepath.Join(t.TempDir(), "graph.json")
	graphJSON := `{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"go"}}]}`
	if err := os.WriteFile(graphFile, []byte(graphJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	var hits []kanbanHit
	h := recordKanbanHits(&hits, http.StatusOK, `{"revision":"r4"}`)
	client := newSessionTestClient(t, h, "")
	run := func(args ...string) int {
		var stdout, stderr strings.Builder
		return agentCLIWorkflow(args, client, &stdout, &stderr)
	}
	if code := run("replace", "wf1", "--file", graphFile, "--revision", "r3", "--author", "agent"); code != exitOK {
		t.Fatalf("replace exit=%d", code)
	}
	if hits[0].method != http.MethodPut || hits[0].path != "/local/api/agent/workflows/wf1" {
		t.Fatalf("replace hit=%v want PUT /workflows/wf1", hits[0])
	}
	if hits[0].body["base_revision"] != "r3" {
		t.Errorf("replace body base_revision=%v want r3", hits[0].body["base_revision"])
	}
	if _, ok := hits[0].body["graph"]; !ok {
		t.Errorf("replace body must forward graph, got %v", hits[0].body)
	}
	if hits[0].body["author"] != "agent" {
		t.Errorf("replace body author=%v want agent", hits[0].body["author"])
	}

	// 缺 --revision → 用法错误退 2，不打网关（整图替换必须带 CAS 基线）。
	{
		var stdout, stderr strings.Builder
		dead := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("gateway must not be called without --revision")
		}, "")
		if code := agentCLIWorkflow([]string{"replace", "wf1", "--file", graphFile}, dead, &stdout, &stderr); code != exitUsage {
			t.Errorf("replace without revision exit=%d want %d", code, exitUsage)
		}
	}
}

func TestCLIScheduleCRUDAndRun(t *testing.T) {
	var hits []kanbanHit
	h := recordKanbanHits(&hits, http.StatusOK, `{"tasks":[]}`)
	client := newSessionTestClient(t, h, "fn")
	run := func(args ...string) int {
		var stdout, stderr strings.Builder
		return agentCLISchedule(args, client, &stdout, &stderr)
	}
	if code := run("list", "--root", "mindfs"); code != exitOK {
		t.Fatalf("list exit=%d", code)
	}
	if code := run("create", "--name", "nightly", "--cron", "0 9 * * *", "--agent", "claude", "--prompt", "go", "--model", "sonnet", "--enabled", "--root", "mindfs"); code != exitOK {
		t.Fatalf("create exit=%d", code)
	}
	if code := run("update", "sch1", "--cron", "0 10 * * *", "--root", "mindfs"); code != exitOK {
		t.Fatalf("update exit=%d", code)
	}
	if code := run("run", "sch1", "--root", "mindfs"); code != exitOK {
		t.Fatalf("run exit=%d", code)
	}
	if code := run("delete", "sch1", "--root", "mindfs"); code != exitOK {
		t.Fatalf("delete exit=%d", code)
	}
	want := []kanbanHit{
		{"GET", "/local/api/agent/schedules", "root=mindfs", nil},
		{"POST", "/local/api/agent/schedules", "", nil},
		{"PUT", "/local/api/agent/schedules/sch1", "", nil},
		{"POST", "/local/api/agent/schedules/sch1/run", "root=mindfs", nil},
		{"DELETE", "/local/api/agent/schedules/sch1", "root=mindfs", nil},
	}
	if len(hits) != len(want) {
		t.Fatalf("hits=%v", hits)
	}
	for i, w := range want {
		if hits[i].method != w.method || hits[i].path != w.path {
			t.Errorf("hit[%d]=%v want %v", i, hits[i], w)
		}
		if !strings.Contains(hits[i].query, "node=fn") {
			t.Errorf("hit[%d].query=%q want node=fn passthrough", i, hits[i].query)
		}
	}
	if !strings.Contains(hits[1].query, "root=mindfs") && hits[1].body["root_id"] != "mindfs" {
		t.Errorf("create root routing: query=%q body=%v", hits[1].query, hits[1].body)
	}
	if hits[1].body["name"] != "nightly" || hits[1].body["task_cron"] != "0 9 * * *" ||
		hits[1].body["agent"] != "claude" || hits[1].body["prompt"] != "go" ||
		hits[1].body["model"] != "sonnet" || hits[1].body["enabled"] != true {
		t.Errorf("create body=%v", hits[1].body)
	}
	if hits[2].body["task_cron"] != "0 10 * * *" {
		t.Errorf("update body=%v", hits[2].body)
	}

	// create 缺必填 → 用法错误退 2。
	{
		var stdout, stderr strings.Builder
		dead := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("gateway must not be called on usage error")
		}, "")
		if code := agentCLISchedule([]string{"create", "--name", "x"}, dead, &stdout, &stderr); code != exitUsage {
			t.Errorf("create missing flags exit=%d want %d", code, exitUsage)
		}
	}
}

func TestCLIKanbanVerbRegistrationAndGlobalFlags(t *testing.T) {
	for _, verb := range []string{"task", "workflow", "schedule"} {
		v, _, handled := splitAgentCLIVerb([]string{verb, "list"})
		if !handled || v != verb {
			t.Errorf("%v: splitAgentCLIVerb handled=%v verb=%q", verb, handled, v)
		}
	}
	// 全局 --confirm / --reason 可放在子命令前。
	v, _, handled := splitAgentCLIVerb([]string{"--confirm", "--reason", "why", "task", "list"})
	if !handled || v != "task" {
		t.Fatalf("leading globals: handled=%v verb=%q", handled, v)
	}
	g, rest, err := extractAgentCLIGlobals([]string{"--confirm", "--reason", "why sync", "list"})
	if err != nil || !g.confirm || g.reason != "why sync" || len(rest) != 1 || rest[0] != "list" {
		t.Fatalf("extractAgentCLIGlobals: g=%+v rest=%v err=%v", g, rest, err)
	}
	g, rest, err = extractAgentCLIGlobals([]string{"--confirm", "--reason=eq form", "list"})
	if err != nil || !g.confirm || g.reason != "eq form" || len(rest) != 1 {
		t.Fatalf("extractAgentCLIGlobals(= form): g=%+v rest=%v err=%v", g, rest, err)
	}
	// 存量 legacy `<rootid> -task <n>` 不受影响。
	if _, _, handled := splitAgentCLIVerb([]string{"myroot", "-task", "12"}); handled {
		t.Error("legacy `<rootid> -task <n>` must stay unhandled by agent CLI")
	}
}

func TestAgentCLIClientGovernanceQueryAttachment(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RawQuery)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c := &agentCLIClient{baseURL: srv.URL, http: srv.Client(), confirm: true, reason: "sync work"}
	if _, err := c.Do(context.Background(), http.MethodPost, "/local/api/agent/tasks/t1/pause", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), http.MethodGet, "/local/api/agent/tasks", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got[0], "confirm=1") || !strings.Contains(got[0], "reason=sync+work") {
		t.Errorf("POST query=%q want confirm=1&reason=sync+work", got[0])
	}
	if strings.Contains(got[1], "confirm") || strings.Contains(got[1], "reason") {
		t.Errorf("GET must not carry governance query: %q", got[1])
	}
}

func TestAgentCLIEntryDispatchesKanbanVerbs(t *testing.T) {
	for _, tc := range []struct{ verb, path string }{
		{"task", "/local/api/agent/tasks"},
		{"workflow", "/local/api/agent/workflows"},
		{"schedule", "/local/api/agent/schedules"},
	} {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			_, _ = w.Write([]byte(`{}`))
		}))
		var stdout, stderr strings.Builder
		handled, err := runAgentCLICommandWithStreams([]string{tc.verb, "list"}, &stdout, &stderr, srv.URL, "ltok", "", false)
		if err != nil || !handled {
			t.Fatalf("%v handled=%v err=%v stderr=%s", tc.verb, handled, err, stderr.String())
		}
		if gotPath != tc.path {
			t.Errorf("%v path=%q want %q", tc.verb, gotPath, tc.path)
		}
		srv.Close()
	}
}

// TestCLIDispatchGlobalReasonReachesTaskEscalate 钉住顶层分发下的全局 --reason：
// extractAgentCLIGlobals 会把子命令之后的 --reason 也当全局剥离，escalate 子命令
// 必须回退读 client.reason，否则必带 reason 的 escalate 会退 2 usage。
func TestCLIDispatchGlobalReasonReachesTaskEscalate(t *testing.T) {
	var hits []kanbanHit
	srv := httptest.NewServer(recordKanbanHits(&hits, http.StatusAccepted,
		`{"action_status":"escalated","event_id":"revt_1","task_id":"task_1","requested_action":"task.cancel","yield_required":true}`))
	defer srv.Close()
	var stdout, stderr strings.Builder
	_, err := runAgentCLICommandWithStreams(
		[]string{"task", "escalate", "task_1", "--action", "task.cancel", "--reason", "probe", "--root", "mindfs"},
		&stdout, &stderr, srv.URL, "ltok", "", false)
	if code := ExitCodeOf(err); code != exitEscalated {
		t.Fatalf("exit=%d want %d (stderr=%s)", code, exitEscalated, stderr.String())
	}
	if len(hits) != 1 {
		t.Fatalf("hits=%d want 1", len(hits))
	}
	if got := hits[0].body["reason"]; got != "probe" {
		t.Fatalf("escalate body reason=%v want probe (body=%v)", got, hits[0].body)
	}
	if got := hits[0].body["action"]; got != "task.cancel" {
		t.Fatalf("escalate body action=%v want task.cancel", got)
	}
}
