package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestCLITaskArchive(t *testing.T) {
	for _, verb := range []string{"archive", "unarchive"} {
		t.Run(verb, func(t *testing.T) {
			var hits []kanbanHit
			client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{}`), "")
			var out, stderr bytes.Buffer
			if code := agentCLITask([]string{verb, "task_1", "--root", "project", "--node", "remote"}, client, &out, &stderr); code != exitOK || len(hits) != 1 {
				t.Fatalf("exit=%d requests=%d %s", code, len(hits), stderr.String())
			}
			hit := hits[0]
			q, err := url.ParseQuery(hit.query)
			if err != nil || hit.method != "POST" || hit.path != "/local/api/agent/tasks/task_1/archive" || q.Get("node") != "remote" || hit.body["root_id"] != "project" || hit.body["archived"] != (verb == "archive") {
				t.Fatalf("bad archive request %+v", hit)
			}
		})
	}
}

func TestCLITaskListArchivedFilter(t *testing.T) {
	for _, tc := range []struct {
		name       string
		flag       string
		wantQuery  string
		wantAbsent bool
	}{
		{"default", "", "", true},
		{"all", "all", "all", false},
		{"only", "only", "only", false},
		{"exclude", "exclude", "exclude", false},
		{"uppercase normalized", "ONLY", "only", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits []kanbanHit
			client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{"items":[]}`), "")
			args := []string{"list", "--root", "project"}
			if tc.flag != "" {
				args = append(args, "--archived", tc.flag)
			}
			var out, stderr bytes.Buffer
			if code := agentCLITask(args, client, &out, &stderr); code != exitOK || len(hits) != 1 {
				t.Fatalf("exit=%d requests=%d stderr=%s", code, len(hits), stderr.String())
			}
			q, err := url.ParseQuery(hits[0].query)
			if err != nil {
				t.Fatalf("parse query %q: %v", hits[0].query, err)
			}
			if q.Get("root") != "project" {
				t.Fatalf("root query = %q", q.Get("root"))
			}
			if tc.wantAbsent {
				if _, ok := q["archived"]; ok {
					t.Fatalf("default list must not send archived query: %q", hits[0].query)
				}
				return
			}
			if q.Get("archived") != tc.wantQuery {
				t.Fatalf("archived query = %q, want %q (query %q)", q.Get("archived"), tc.wantQuery, hits[0].query)
			}
		})
	}

	t.Run("node and root route together", func(t *testing.T) {
		var hits []kanbanHit
		client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{"items":[]}`), "")
		var out, stderr bytes.Buffer
		if code := agentCLITask([]string{"list", "--root", "project", "--node", "remote", "--archived", "only"}, client, &out, &stderr); code != exitOK || len(hits) != 1 {
			t.Fatalf("exit=%d requests=%d stderr=%s", code, len(hits), stderr.String())
		}
		q, err := url.ParseQuery(hits[0].query)
		if err != nil || hits[0].path != "/local/api/agent/tasks" || q.Get("root") != "project" || q.Get("node") != "remote" || q.Get("archived") != "only" {
			t.Fatalf("list routed request hit=%+v query=%v", hits[0], q)
		}
	})

	t.Run("invalid is usage error without request", func(t *testing.T) {
		var hits []kanbanHit
		client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusOK, `{"items":[]}`), "")
		var out, stderr bytes.Buffer
		code := agentCLITask([]string{"list", "--archived", "latest"}, client, &out, &stderr)
		if code != exitUsage || len(hits) != 0 || !strings.Contains(stderr.String(), "--archived") {
			t.Fatalf("exit=%d requests=%d stderr=%s", code, len(hits), stderr.String())
		}
	})
}

func TestCLITaskArchiveFailClosedExitCode(t *testing.T) {
	for _, verb := range []string{"archive", "unarchive"} {
		t.Run(verb, func(t *testing.T) {
			var hits []kanbanHit
			body := `{"action_status":"fail_closed","exit_code":13,"code":"user_action_required","message":"task archive requires user action"}`
			client := newSessionTestClient(t, recordKanbanHits(&hits, http.StatusForbidden, body), "")
			var out, stderr bytes.Buffer
			code := agentCLITask([]string{verb, "task_1", "--root", "project"}, client, &out, &stderr)
			if code != exitDenied || len(hits) != 1 {
				t.Fatalf("exit=%d want %d requests=%d stderr=%s", code, exitDenied, len(hits), stderr.String())
			}
			if !strings.Contains(stderr.String(), "denied:") || !strings.Contains(stderr.String(), "task archive requires user action") {
				t.Fatalf("missing fail_closed hint: %s", stderr.String())
			}
		})
	}
}

func TestMCPTaskListArchivedFilterAndArchiveTools(t *testing.T) {
	var calls []string
	h := func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}
	client := newSessionTestClient(t, h, "")
	replies, err := runMCPToolset(t, client, mcpCall(1, "task_list", map[string]any{"archived": "only"}))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(replies) != 1 || len(calls) != 1 {
		t.Fatalf("replies=%v calls=%v", replies, calls)
	}
	q, err := url.ParseQuery(strings.SplitN(calls[0], "?", 2)[1])
	if err != nil || q.Get("archived") != "only" || q.Get("root") != "proj" {
		t.Fatalf("task_list call = %q (err %v)", calls[0], err)
	}

	tools := newMCPToolset(nil, "", "").tools()
	foundList := false
	for _, tool := range tools {
		if tool.Name != "task_list" {
			continue
		}
		foundList = true
		props, _ := tool.InputSchema["properties"].(map[string]any)
		archived, _ := props["archived"].(map[string]any)
		desc, _ := archived["description"].(string)
		if !strings.Contains(desc, "all") || !strings.Contains(desc, "only") || !strings.Contains(desc, "exclude") {
			t.Fatalf("task_list archived schema = %#v", archived)
		}
		if !strings.Contains(tool.Description, "archived=only") || !strings.Contains(tool.Description, "已归档") {
			t.Fatalf("task_list description = %q", tool.Description)
		}
	}
	if !foundList {
		t.Fatal("task_list tool missing")
	}
}

func TestMCPTaskArchiveRoundTrip(t *testing.T) {
	var states []bool
	client := newSessionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Archived *bool `json:"archived"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Archived == nil || r.URL.Path != "/local/api/agent/tasks/t1/archive" || r.URL.Query().Get("node") != "remote" {
			t.Error("bad archive request")
			return
		}
		states = append(states, *body.Archived)
		w.Write([]byte(`{}`))
	}, "")
	args := map[string]any{"task_id": "t1", "node": "remote"}
	_, err := runMCPToolset(t, client, mcpCall(1, "task_archive", args)+mcpCall(2, "task_unarchive", args))
	if err != nil || len(states) != 2 || !states[0] || states[1] {
		t.Fatalf("archive states=%v err=%v", states, err)
	}
}
