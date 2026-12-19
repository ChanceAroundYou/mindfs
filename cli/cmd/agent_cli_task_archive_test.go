package main

import (
	"bytes"
	"net/http"
	"net/url"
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
