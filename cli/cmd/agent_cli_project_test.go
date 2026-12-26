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
	for _, a := range [][]string{{"status"}, {"select", "--agent", "codex", "--model", "gpt-6.3-astra", "--effort", "high"}, {"create-task", "做诊断", "--name", "诊断", "--worktree"}} {
		if code := run(a...); code != 0 {
			t.Fatalf("%v exit %d", a, code)
		}
	}
	if len(hits) != 3 || hits[0].method != "GET" || hits[0].query != "root=mindfs" || hits[0].path != "/local/api/agent/project" || hits[1].path != "/local/api/agent/project/select" || hits[1].body["effort"] != "high" || hits[1].body["model"] != "gpt-6.3-astra" || hits[1].body["agent"] != "codex" || hits[2].path != "/local/api/agent/project/tasks" || hits[2].body["input"] != "做诊断" || hits[2].body["name"] != "诊断" || hits[2].body["create_worktree"] != true {
		t.Fatalf("requests=%v", hits)
	}
	for _, a := range [][]string{{"select", "--agent", "codex"}, {"create-task", "x", "--workflow", "w"}, {"status", "--node", "fn"}, {"create-task", " "}, {"approve", "x"}} {
		if code := run(a...); code == exitOK {
			t.Fatalf("accepted %v", a)
		}
	}
	if len(hits) != 3 {
		t.Fatal("invalid command reached server")
	}
}
