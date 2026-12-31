package main

import (
	"net/http"
	"strings"
	"testing"
)

// 旧 `<rootid> -task <n>` 与 `task get #N` 都必须走统一网关；网关本地回放
// 与 Web 看板相同的 /api/tasks handler。
func TestCLITaskGetByNumberUsesUnifiedGateway(t *testing.T) {
	var hits []kanbanHit
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, kanbanHit{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery})
		if r.URL.Path == "/local/api/agent/tasks/task_1" {
			_, _ = w.Write([]byte(`{"task":{"id":"task_1"},"wake_diagnostic":{"processing":"unknown"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"task":{"id":"task_1","task_number":12}}]}`))
	})

	var stdout, stderr strings.Builder
	client := newSessionTestClient(t, h, "")
	if code := agentCLITask([]string{"get", "#12", "--root", "mindfs"}, client, &stdout, &stderr); code != exitOK {
		t.Fatalf("task get #12 exit=%d stderr=%q", code, stderr.String())
	}
	if len(hits) != 2 || hits[1].path != "/local/api/agent/tasks/task_1" || hits[0].method != http.MethodGet || hits[0].path != "/local/api/agent/tasks" {
		t.Fatalf("hits=%v", hits)
	}
	if !strings.Contains(hits[0].query, "root=mindfs") || !strings.Contains(hits[0].query, "task_number=12") || !strings.Contains(hits[0].query, "limit=1") {
		t.Fatalf("query=%q", hits[0].query)
	}
	if !strings.Contains(stdout.String(), `"wake_diagnostic"`) {
		t.Fatalf("stdout=%q", stdout.String())
	}

	hits = nil
	var legacyOut strings.Builder
	if err := handleTaskCommandWithClient(client, "", false, "mindfs", "12", &legacyOut); err != nil {
		t.Fatalf("legacy -task: %v", err)
	}
	if len(hits) != 2 || hits[0].path != "/local/api/agent/tasks" || hits[1].path != "/local/api/agent/tasks/task_1" {
		t.Fatalf("legacy hits=%v", hits)
	}
	if !strings.Contains(legacyOut.String(), `"id":"task_1"`) {
		t.Fatalf("legacy stdout=%q", legacyOut.String())
	}
}

func TestCLITaskMessageByNumberTargetsExactCard(t *testing.T) {
	for _, number := range []string{"298", "299"} {
		var posts int
		client := newSessionTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("node") != "worker" {
				t.Errorf("lost node %v", r.URL)
			}
			if r.Method == "GET" {
				if r.URL.Query().Get("root") != "ice" || r.URL.Query().Get("task_number") != "298" {
					t.Errorf("wrong lookup %v", r.URL)
				}
				_, _ = w.Write([]byte(`{"items":[{"task":{"id":"task_1","task_number":` + number + `}}]}`))
				return
			}
			posts++
			if r.Method != "POST" || r.URL.Path != "/local/api/agent/tasks/task_1/messages" {
				t.Errorf("unexpected write %s %v", r.Method, r.URL)
			}
			_, _ = w.Write([]byte(`{"queued":true}`))
		}), "")
		var out, stderr strings.Builder
		code := agentCLITask([]string{"message", "#298", "修正报告，不重跑", "--node", "worker", "--root", "ice"}, client, &out, &stderr)
		if number == "298" && (code != exitOK || posts != 1) || number != "298" && (code == exitOK || posts != 0) {
			t.Errorf("number=%s code=%d posts=%d stderr=%s", number, code, posts, stderr.String())
		}
	}
}
