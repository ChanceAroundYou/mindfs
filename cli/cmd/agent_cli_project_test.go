package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIProject(t *testing.T) {
	var hits []kanbanHit
	s := httptest.NewServer(recordKanbanHits(&hits, http.StatusOK, `{"root_id":"mindfs","model":"codex gpt-6.3-astra"}`))
	defer s.Close()
	run := func(args ...string) int {
		t.Helper()
		var out, stderr strings.Builder
		code, err := agentCLIDispatch(append([]string{"project", "--root", "mindfs"}, args...), &out, &stderr, s.URL, "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	for _, a := range [][]string{{"status"}, {"select", "--agent", "codex", "--model", "gpt-6.3-astra", "--effort", "high"}, {"create-task", "做诊断", "--name", "诊断", "--worktree"}, {"renew-read", "--project", "p", "--generation", "2"}, {"renew-task", "--project", "p", "--task", "t", "--generation", "3"}, {"task-preflight", "--project", "p", "--task", "t"}, {"takeover-task", "--project", "p", "--task", "t", "--binding", "none", "--generation", "0"}} {
		if code := run(a...); code != 0 {
			t.Fatalf("%v exit %d", a, code)
		}
	}
	if len(hits) != 7 || hits[0].method != "GET" || hits[0].query != "root=mindfs" || hits[0].path != "/local/api/agent/project" || hits[1].path != "/local/api/agent/project/select" || hits[1].body["effort"] != "high" || hits[1].body["model"] != "gpt-6.3-astra" || hits[1].body["agent"] != "codex" || hits[2].path != "/local/api/agent/project/tasks" || hits[2].body["input"] != "做诊断" || hits[2].body["name"] != "诊断" || hits[2].body["create_worktree"] != true || hits[3].path != "/local/api/agent/project/renew-read" || hits[3].body["generation"] != float64(2) || hits[4].path != "/local/api/agent/project/renew-task" || hits[4].body["task_id"] != "t" || hits[5].path != "/local/api/agent/project/task-preflight" || hits[5].query != "root=mindfs&project=p&task=t" || hits[6].path != "/local/api/agent/project/takeover-task" || hits[6].body["binding_state"] != "none" {
		t.Fatalf("requests=%v", hits)
	}
	for _, a := range [][]string{{"select", "--agent", "codex"}, {"create-task", "x", "--workflow", "w"}, {"create-task", " "}, {"approve", "x"}, {"renew-read", "--project", "p"}, {"renew-task", "--project", "p", "--generation", "3"}, {"renew-read", "--project", "p", "--generation", "0"}, {"task-preflight", "--project", "p"}, {"takeover-task", "--project", "p", "--task", "t", "--generation", "0"}} {
		if code := run(a...); code == exitOK {
			t.Fatalf("accepted %v", a)
		}
	}
	if run("status", "--node", "fn") != 0 || len(hits) != 8 || hits[7].query != "node=fn&root=mindfs" {
		t.Fatal("remote project status", hits)
	}
	if run("select", "--node", "fn", "--agent", "codex", "--model", "test") != 0 || run("create-task", "--node", "fn", "--task-key", "one", "report") != 0 || len(hits) != 10 || hits[8].query != "node=fn&root=mindfs" || hits[9].body["request_id"] != "one" {
		t.Fatalf("remote write routes: %+v", hits)
	}
	if run("create-task", "--node", "fn", "--task-key", " bad", "report") == 0 || run("takeover-task", "--node", "fn", "--project", "p", "--task", "a", "--generation", "1", "--binding", "bound") == 0 {
		t.Fatal("accepted unbound remote write")
	}
	if len(hits) != 10 {
		t.Fatal("invalid command reached server")
	}
}

func TestTaskCreateReportsPendingProjectHandoff(t *testing.T) {
	var hits []kanbanHit
	s := httptest.NewServer(recordKanbanHits(&hits, http.StatusOK, `{"task":{"id":"task-1"},"project_handoff_pending":true}`))
	defer s.Close()
	var out, stderr strings.Builder
	code, err := agentCLIDispatch([]string{"task", "--root", "mindfs", "create", "work"}, &out, &stderr, s.URL, "", "", false)
	if err != nil || code != 0 || !strings.Contains(stderr.String(), "接管尚未完成") || !strings.Contains(out.String(), "task-1") {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, out.String(), stderr.String())
	}
}

// TestCLIProjectReviewReply pins the restricted local reply entry: no --root
// and no --node are needed or allowed, the reply goes to the local reply route
// by original request number only, and invalid uses never reach the server.
func TestCLIProjectReviewReply(t *testing.T) {
	var hits []kanbanHit
	s := httptest.NewServer(recordKanbanHits(&hits, http.StatusAccepted, `{"request_id":"psr:abc","state":"replied","reply_received":true,"wake_dispatched":true,"execution":"unknown"}`))
	defer s.Close()
	run := func(args ...string) (int, string) {
		t.Helper()
		var out, stderr strings.Builder
		code, err := agentCLIDispatch(args, &out, &stderr, s.URL, "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		return code, stderr.String()
	}

	// Positive: bound to the caller session by the server; no target field.
	code, _ := run("project", "review-reply", "--request", "psr:abc", "--reply", "  keep the change; tests pass  ")
	if code != exitOK {
		t.Fatalf("review-reply exit %d", code)
	}
	if len(hits) != 1 || hits[0].method != "POST" || hits[0].path != "/local/api/agent/project-session-review/reply" ||
		hits[0].query != "" || hits[0].body["request_id"] != "psr:abc" || hits[0].body["reply"] != "keep the change; tests pass" {
		t.Fatalf("requests=%v", hits)
	}
	// An explicit --root is harmless but adds no root query: the route is local-only.
	if code, _ := run("project", "--root", "mindfs", "review-reply", "--request", "psr:abc", "--reply", "ok"); code != exitOK || len(hits) != 2 || hits[1].query != "" {
		t.Fatalf("rooted replay: code=%d hits=%v", code, hits)
	}
	// --node is rejected: cross-node replies are not available.
	if code, _ := run("project", "--node", "fn", "review-reply", "--request", "psr:abc", "--reply", "ok"); code == exitOK || len(hits) != 2 {
		t.Fatalf("node reply accepted: code=%d hits=%v", code, hits)
	}
	// Invalid uses never reach the server.
	for _, a := range [][]string{
		{"project", "review-reply", "--reply", "ok"},
		{"project", "review-reply", "--request", "psr:abc"},
		{"project", "review-reply", "--request", "psr:abc", "--reply", "   "},
		{"project", "review-reply", "--request", " psr:abc", "--reply", "ok"},
		{"project", "review-reply", "--request", strings.Repeat("r", 129), "--reply", "ok"},
		{"project", "review-reply", "--request", "psr:abc", "--reply", "ok", "extra"},
		{"project", "review-reply", "--request", "psr:abc", "--reply", strings.Repeat("x", (64<<10)+1)},
	} {
		if code, _ := run(a...); code == exitOK {
			t.Fatalf("accepted %q", a)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("invalid command reached server: %v", hits)
	}
	// The usage text carries the exact command so ordinary chat can discover it.
	code, stderrText := run("project")
	if code == exitOK || !strings.Contains(stderrText, "mindfs project review-reply --request") {
		t.Fatalf("usage missing review-reply: code=%d", code)
	}
}
