package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

func TestGatewayManagedArchive(t *testing.T) {
	f := newGovernanceFixture(t)
	ctx := context.Background()
	db, err := kanban.NewTaskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.UpdateTaskStatus(ctx, f.taskID, kanban.StatusSuccess, true); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{f.chatTok, f.workerTok} {
		for _, v := range []string{"true", "false"} {
			rec := f.do(t, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/archive", token, `{"root_id":"`+f.root.ID+`","archived":`+v+`}`)
			task, err := db.GetTask(ctx, f.taskID)
			if rec.Code != 200 || err != nil || (task.ArchivedAt != "") != (v == "true") {
				t.Fatalf("status=%d err=%v", rec.Code, err)
			}
		}
	}
}

func operatorRequest(f *governanceFixture, method, target, password, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	req.SetBasicAuth("admin", password)
	req.Header.Set(localHeaderName, localHeaderValue)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func TestGatewayOperatorArchiveLifecycleAndVisibility(t *testing.T) {
	f := newGovernanceFixture(t)
	authStore, password := gatewayOperatorStore(t)
	f.handler.AppContext.Auth = authStore
	ctx := context.Background()
	db, err := kanban.NewTaskStore(f.root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	if err := db.UpdateTaskStatus(ctx, f.taskID, kanban.StatusSuccess, true); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	listIDs := func(query string) []string {
		rec := operatorRequest(f, http.MethodGet, "/local/api/agent/tasks?"+query, password, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list %s: status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var payload struct {
			Items []kanban.TaskDetail `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode list %s: %v", query, err)
		}
		ids := make([]string, 0, len(payload.Items))
		for _, item := range payload.Items {
			ids = append(ids, item.Task.ID)
		}
		return ids
	}
	contains := func(ids []string, want string) bool {
		for _, id := range ids {
			if id == want {
				return true
			}
		}
		return false
	}

	archiveBody := `{"root_id":"` + f.root.ID + `","archived":true}`
	rec := operatorRequest(f, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/archive", password, archiveBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var archived kanban.TaskDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &archived); err != nil || archived.Task.ArchivedAt == "" {
		t.Fatalf("archive response = %s (err %v)", rec.Body.String(), err)
	}

	if !contains(listIDs("root="+f.root.ID), f.taskID) {
		t.Fatalf("default list hides archived task: %v", listIDs("root="+f.root.ID))
	}
	if ids := listIDs("root=" + f.root.ID + "&archived=only"); len(ids) != 1 || ids[0] != f.taskID {
		t.Fatalf("archived=only = %v", ids)
	}
	if ids := listIDs("root=" + f.root.ID + "&archived=exclude"); len(ids) != 0 {
		t.Fatalf("archived=exclude = %v (default list includes archived but exclude must drop it)", ids)
	}

	detailRec := operatorRequest(f, http.MethodGet, "/local/api/agent/tasks/"+f.taskID+"?root="+f.root.ID, password, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail archived task: status=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detail kanban.TaskDetail
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil || detail.Task.ArchivedAt == "" || detail.Task.Status != kanban.StatusSuccess {
		t.Fatalf("archived detail = %s (err %v)", detailRec.Body.String(), err)
	}

	unarchiveBody := `{"root_id":"` + f.root.ID + `","archived":false}`
	rec = operatorRequest(f, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/archive", password, unarchiveBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("unarchive: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var unarchived kanban.TaskDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &unarchived); err != nil || unarchived.Task.ArchivedAt != "" || unarchived.Task.Status != kanban.StatusSuccess {
		t.Fatalf("unarchive response = %s (err %v)", rec.Body.String(), err)
	}
	if ids := listIDs("root=" + f.root.ID + "&archived=only"); len(ids) != 0 {
		t.Fatalf("after unarchive archived=only = %v", ids)
	}

	pending, err := f.svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: f.root.ID})
	if err != nil {
		t.Fatalf("create pending task: %v", err)
	}
	rec = operatorRequest(f, http.MethodPost, "/local/api/agent/tasks/"+pending.Task.ID+"/archive", password, `{"root_id":"`+f.root.ID+`","archived":true}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("archive pending: status=%d want 409 body=%s", rec.Code, rec.Body.String())
	}
	rec = operatorRequest(f, http.MethodPost, "/local/api/agent/tasks/task_missing/archive", password, `{"root_id":"`+f.root.ID+`","archived":true}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("archive missing: status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}
	rec = operatorRequest(f, http.MethodGet, "/local/api/agent/tasks/task_missing?root="+f.root.ID, password, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("detail missing: status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}
}

func TestGatewayOperatorArchiveRoutesRemoteNode(t *testing.T) {
	f := newGovernanceFixture(t)
	authStore, password := gatewayOperatorStore(t)
	f.handler.AppContext.Auth = authStore
	type forwarded struct {
		method, path, query, auth, contentType, body string
	}
	var calls []forwarded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls = append(calls, forwarded{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type"), body: string(raw)})
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[{"task":{"id":"` + f.taskID + `","status":"success","archived_at":"2026-12-22T00:00:00Z"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"task":{"id":"` + f.taskID + `","archived_at":"2026-12-22T00:00:00Z"}}`))
	}))
	defer srv.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{Nodes: func() []agentgw.Node {
		return []agentgw.Node{{ID: "remote", Name: "remote", URL: srv.URL}}
	}})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	f.handler.AgentRouter = router

	rec := operatorRequest(f, http.MethodPost,
		"/local/api/agent/tasks/"+f.taskID+"/archive?node=remote&root="+url.QueryEscape(f.root.ID)+"&confirm=true&reason=why",
		password, `{"root_id":"`+f.root.ID+`","archived":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("remote archive: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(calls) != 1 {
		t.Fatalf("remote calls = %+v", calls)
	}
	call := calls[0]
	callQuery, err := url.ParseQuery(call.query)
	if err != nil {
		t.Fatalf("parse remote query %q: %v", call.query, err)
	}
	if call.method != http.MethodPost || call.path != "/api/tasks/"+f.taskID+"/archive" ||
		callQuery.Get("root") != f.root.ID || callQuery.Get("node") != "" ||
		callQuery.Get("confirm") != "" || callQuery.Get("reason") != "" || callQuery.Get("user") == "" {
		t.Fatalf("remote archive forwarded = %+v query=%v", call, callQuery)
	}
	if call.auth != "" || !strings.Contains(call.body, `"archived":true`) {
		t.Fatalf("remote archive leaked credentials or lost body: %+v", call)
	}

	calls = nil
	rec = f.do(t, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/archive?node=remote", f.chatTok, `{"root_id":"`+f.root.ID+`","archived":false}`)
	if rec.Code != 200 || len(calls) != 1 || calls[0].path != "/api/tasks/"+f.taskID+"/archive" || !strings.Contains(calls[0].body, `"archived":false`) {
		t.Fatalf("remote managed unarchive: status=%d calls=%d", rec.Code, len(calls))
	}

	calls = nil
	rec = operatorRequest(f, http.MethodGet, "/local/api/agent/tasks?node=remote&root="+url.QueryEscape(f.root.ID)+"&archived=only", password, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("remote list: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(calls) != 1 {
		t.Fatalf("remote list calls = %+v", calls)
	}
	call = calls[0]
	callQuery, err = url.ParseQuery(call.query)
	if err != nil {
		t.Fatalf("parse remote list query %q: %v", call.query, err)
	}
	if call.method != http.MethodGet || call.path != "/api/tasks" || callQuery.Get("archived") != "only" ||
		callQuery.Get("root") != f.root.ID || callQuery.Get("node") != "" {
		t.Fatalf("remote list forwarded = %+v query=%v", call, callQuery)
	}

	calls = nil
	rec = operatorRequest(f, http.MethodGet, "/local/api/agent/tasks/"+f.taskID+"?node=remote&root="+url.QueryEscape(f.root.ID), password, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("remote detail: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(calls) != 1 {
		t.Fatalf("remote detail calls = %+v", calls)
	}
	call = calls[0]
	callQuery, err = url.ParseQuery(call.query)
	if err != nil {
		t.Fatalf("parse remote detail query %q: %v", call.query, err)
	}
	if call.method != http.MethodGet || call.path != "/api/tasks" || callQuery.Get("task_id") != f.taskID || callQuery.Get("limit") != "1" {
		t.Fatalf("remote detail forwarded = %+v query=%v", call, callQuery)
	}
}
