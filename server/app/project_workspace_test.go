package app

import (
	"encoding/json"
	"fmt"
	"mindfs/server/internal/kanban"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProjectWorkspace(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, handler)
	h := handler.Routes()
	request := func(method, path string, data map[string]any, code int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(data)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != code {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, code, rec.Body.String())
		}
		var out map[string]any
		if code == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	path := "/api/project-workspace?root_id=" + root.ID
	get := func() map[string]any { return request("GET", path, nil, 200) }
	post := func(action string, v map[string]any, body map[string]any, code int) {
		t.Helper()
		if body == nil {
			body = map[string]any{}
		}
		body["action"] = action
		body["token"] = v["token"]
		request("POST", path, body, code)
	}
	cold := get()
	if cold["enabled"] != false || f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal(cold)
	}
	post("initialize", cold, nil, 204)
	post("initialize", cold, nil, 409)
	pre := get()
	if pre["enabled"] != true || pre["active"] != false {
		t.Fatal(pre)
	}
	post("message", pre, map[string]any{"body": "no grant", "request_id": "disabled"}, 409)
	post("save", pre, map[string]any{"goal": "clean power", "stage": "testing", "roadmap": "one\ntwo"}, 204)
	post("save", pre, map[string]any{"goal": "stale"}, 409)
	pre = get()
	if pre["goal"] != "clean power" || pre["stage"] != "testing" || pre["roadmap"] != "one\ntwo" {
		t.Fatal(pre)
	}
	post("issue_read", pre, nil, 204)
	ready := get()
	if ready["active"] != true {
		t.Fatal(ready)
	}
	for i := 0; i < 2; i++ {
		post("message", ready, map[string]any{"body": "what is next?", "request_id": "one"}, 204)
	}
	deadline := time.Now().Add(12 * time.Second)
	for {
		current := get()
		rows := current["messages"].([]any)
		if len(rows) == 1 && rows[0].(map[string]any)["answer"] == "reply:project-main" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing authoritative answer: %v", current)
		}
		time.Sleep(60 * time.Millisecond)
	}
	main, found, err := ws.Kanban.ResolveProjectContext(ctx, root.ID, ready["project_id"].(string), kanban.ProjectMainContextKey)
	if err != nil || !found {
		t.Fatal("missing main context", err)
	}
	messages, err := ws.Kanban.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || len(messages) != 1 {
		t.Fatal("duplicate posted", err)
	}
	env, prompt, err := ws.Kanban.ProjectDialogTurnPrompt(ctx, messages[0])
	if err != nil || env.RawInput != "what is next?" || !strings.Contains(prompt, "clean power") {
		t.Fatal("plan is missing or rewrote user input", err)
	}
	history := request("GET", path+"&before=1", nil, 200)
	if len(history["messages"].([]any)) != 0 {
		t.Fatal("wrong pagination boundary")
	}
	post("message", get(), map[string]any{"body": "different input", "request_id": "one"}, 409)
	post("default", get(), map[string]any{"use_router": true}, 204)
	if get()["use_router"] != true {
		t.Fatal("default not saved")
	}
	create := map[string]any{"name": "example", "input": "review example", "project_default": true, "root_id": root.ID}
	task := request("POST", "/api/tasks", create, 200)["task"].(map[string]any)
	pilot := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", task["id"], root.ID), nil, 200)
	if pilot["owner"] != "project" || pilot["eligible"] != true {
		t.Fatalf("not handed off: %v", pilot)
	}
	request("POST", "/api/tasks", create, 409)
	list, err := ws.Kanban.ListTasks(ctx, root.ID, kanban.ListTasksOptions{})
	if err != nil || len(list) != 1 {
		t.Fatal("occupied slot created extra task", err)
	}
	if got := get(); got["pilot_task"] != task["id"] || got["occupied"] != true {
		t.Fatal("wrong pilot status", got)
	}
	posted, err := ws.Kanban.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || len(posted) != 2 || !strings.Contains(posted[1].Body, task["id"].(string)) || !strings.Contains(posted[1].Body, "review example") {
		t.Fatal("missing handoff", posted, err)
	}
	create["start_immediately"] = false
	deferred := request("POST", "/api/tasks", create, 200)["task"].(map[string]any)
	if got := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", deferred["id"], root.ID), nil, 200); got["owner"] != "legacy" || got["binding_state"] != "none" {
		t.Fatal("explicit deferred start was changed", got)
	}
	post("default", get(), map[string]any{"use_router": false}, 204)
	post("revoke_read", get(), nil, 204)
	if get()["active"] != false {
		t.Fatal("still active")
	}
	mgr.SetRole("worker")
	request("GET", path, nil, 403)
}
