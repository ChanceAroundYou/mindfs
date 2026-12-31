package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

func TestManagedSessionWakeGatewayReceiptAndCASCancel(t *testing.T) {
	app, root, manager := newWindowTestApp(t)
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	chat, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: app, NodeName: "local", LocalListenAddr: "127.0.0.1:7331"}
	id := agentgw.CallerIdentity{Role: agentgw.RoleChat, UserID: "acct", NodeName: "local", RootID: root, SessionKey: chat.Key}
	do := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Host = "127.0.0.1:7331"
		req.Header.Set("X-MindFS-Local", "1")
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), sessionCallerKey{}, id))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		return rec
	}
	created := do(http.MethodPost, "/local/api/agent/session-wake", `{"after":"10m","prompt":"continue only with user approval"}`)
	var wake map[string]any
	if created.Code != http.StatusOK || json.Unmarshal(created.Body.Bytes(), &wake) != nil || wake["id"] == "" || wake["status"] != "waiting" {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	if !strings.Contains(created.Body.String(), "due_at") || !strings.Contains(created.Body.String(), "prompt") {
		t.Fatalf("write receipt lacks wake fields: %s", created.Body.String())
	}
	got := do(http.MethodGet, "/local/api/agent/session-wake", "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"`+wake["id"].(string)+`"`) {
		t.Fatalf("get status=%d body=%s", got.Code, got.Body.String())
	}
	cancelled := do(http.MethodDelete, "/local/api/agent/session-wake?id="+wake["id"].(string), "")
	if cancelled.Code != http.StatusOK || !strings.Contains(cancelled.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancel status=%d body=%s", cancelled.Code, cancelled.Body.String())
	}
	stale := do(http.MethodDelete, "/local/api/agent/session-wake?id="+wake["id"].(string), "")
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale cancel status=%d body=%s, want conflict", stale.Code, stale.Body.String())
	}
}

func TestManagedSessionWakeRejectsWrongCallerAndTargetOverrides(t *testing.T) {
	app, root, _ := newWindowTestApp(t)
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	h := &HTTPHandler{AppContext: app, NodeName: "local", LocalListenAddr: "127.0.0.1:7331"}
	base := agentgw.CallerIdentity{Role: agentgw.RoleChat, UserID: "acct", NodeName: "local", RootID: root, SessionKey: "s"}
	for _, tc := range []struct {
		name, target string
		mutate       func(*agentgw.CallerIdentity)
	}{
		{"different account", "/local/api/agent/session-wake", func(id *agentgw.CallerIdentity) { id.UserID = "other" }},
		{"task caller", "/local/api/agent/session-wake", func(id *agentgw.CallerIdentity) { id.TaskID = "task" }},
		{"root override", "/local/api/agent/session-wake?root=elsewhere", func(*agentgw.CallerIdentity) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := base
			tc.mutate(&id)
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Host = "127.0.0.1:7331"
			req = req.WithContext(context.WithValue(req.Context(), sessionCallerKey{}, id))
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden && rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestWebSessionWakeGETDeleteAndAccountScope(t *testing.T) {
	app, root, manager := newWindowTestApp(t)
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	chat, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: app}
	call := func(method, target string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		return rec
	}
	before := call(http.MethodGet, "/api/session-wakes/"+chat.Key+"?root="+root)
	if before.Code != http.StatusOK || strings.TrimSpace(before.Body.String()) != "null" {
		t.Fatalf("pre-schedule GET status=%d body=%s", before.Code, before.Body.String())
	}
	wake, err := app.ScheduleSessionWake(context.Background(), root, chat.Key, time.Minute, "user authorized this reminder")
	if err != nil {
		t.Fatal(err)
	}
	get := call(http.MethodGet, "/api/session-wakes/"+chat.Key+"?root="+root)
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"id":"`+wake.ID+`"`) {
		t.Fatalf("GET status=%d body=%s", get.Code, get.Body.String())
	}
	otherApp, _, _ := newWindowTestApp(t)
	otherApp.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "other-acct")
	otherHandler := &HTTPHandler{AppContext: otherApp}
	foreignReq := httptest.NewRequest(http.MethodGet, "/api/session-wakes/"+chat.Key+"?root="+root, nil)
	foreignRec := httptest.NewRecorder()
	otherHandler.Routes().ServeHTTP(foreignRec, foreignReq)
	if foreignRec.Code == http.StatusOK && strings.Contains(foreignRec.Body.String(), wake.ID) {
		t.Fatalf("another account read wake: %s", foreignRec.Body.String())
	}
	del := call(http.MethodDelete, "/api/session-wakes/"+chat.Key+"?root="+root+"&user=acct&id="+wake.ID)
	if del.Code != http.StatusOK || !strings.Contains(del.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("DELETE status=%d body=%s", del.Code, del.Body.String())
	}
	missing := call(http.MethodGet, "/api/session-wakes/"+chat.Key+"?root="+root)
	if missing.Code != http.StatusOK || !strings.Contains(missing.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("empty GET status=%d body=%s", missing.Code, missing.Body.String())
	}
}
