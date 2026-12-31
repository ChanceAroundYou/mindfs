package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

func TestGatewayWorkerMessageUsesVerifiedOriginAndTargetTask(t *testing.T) {
	f := newGovernanceFixture(t)
	target := "/local/api/agent/tasks/" + f.taskID + "/messages"
	body := `{"body":"worker progress","client_message_id":"worker-1","origin":"user","source":"user","scope":"project","project_id":"spoof","workflow_choice":"specified","workflow_version_id":"forged","agent":"forged","model":"forged","effort":"high","fast_service":"on","agent_mode":"forged","timeline":"forged","reply_id":"forged","reply_to_id":"forged","attachments":[{"name":"forged"}]}`
	for i := 0; i < 2; i++ {
		rec := f.do(t, http.MethodPost, target, f.workerTok, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("post %d: %d %s", i, rec.Code, rec.Body.String())
		}
		result := decodeGovernanceBody(t, rec)
		msg, ok := result["message"].(map[string]any)
		if !ok || msg["task_id"] != f.taskID || msg["origin"] != "worker" || msg["source"] != "worker" || msg["project_routing"] != nil || result["queued"] != (i == 0) {
			t.Fatalf("post %d: %v", i, result)
		}
		if choice := msg["workflow_choice"]; choice != nil && choice != "empty" {
			t.Fatalf("worker workflow choice survived: %v", msg)
		}
		for _, key := range []string{"workflow_version_id", "agent", "model", "effort", "fast_service", "agent_mode", "timeline", "reply_id", "reply_to_id", "attachments"} {
			if _, exists := msg[key]; exists {
				t.Fatalf("worker execution field %s survived: %v", key, msg)
			}
		}
	}
	// A user cannot take over the worker's stable key or change its source.
	rec := f.do(t, http.MethodPost, target, f.chatTok, `{"body":"worker progress","client_message_id":"worker-1","source":"worker"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("cross-origin retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	svc, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := svc.TaskMessages(context.Background(), f.taskID, f.root.ID, "")
	if err != nil || len(messages) != 1 || messages[0].Origin != "worker" {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
}

func TestGatewayWorkerReportAcrossProjectTasks(t *testing.T) {
	f := newGovernanceFixture(t)
	detail, err := f.svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: f.root.ID})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodPost, "/local/api/agent/tasks/"+detail.Task.ID+"/messages", f.workerTok, `{"body":"cross task"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("cross task status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGatewayChatCannotClaimWorkerOrigin(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := f.do(t, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/messages", f.chatTok, `{"body":"user input","origin":"worker"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGatewayWorkerMessageKeepsTargetRecheck(t *testing.T) {
	f := newGovernanceFixture(t)
	called := false
	f.handler.TargetExecutionRecheck = func(_ context.Context, req actionclass.Request) error {
		called = true
		return actionclass.ErrMandateMissing
	}
	rec := f.do(t, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/messages", f.workerTok, `{"body":"progress"}`)
	if !called || rec.Code != http.StatusForbidden {
		t.Fatalf("called=%v status=%d body=%s", called, rec.Code, rec.Body.String())
	}
	svc, err := f.svc.ActivityServiceForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := svc.TaskMessages(context.Background(), f.taskID, f.root.ID, "")
	if err != nil || len(messages) != 0 {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
}

func TestReportRouteOnlyPostsTaskMessages(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		allowed      bool
	}{
		{"POST", "/local/api/agent/tasks/t/messages", true},
		{"GET", "/local/api/agent/tasks/t/messages", false},
		{"DELETE", "/local/api/agent/tasks/t/messages/m", false},
		{"POST", "/local/api/agent/tasks/t/start", false},
		{"POST", "/local/api/agent/tasks/t/messages/m", false},
		{"POST", "/local/api/agent/sessions/t/messages", false},
	} {
		request, err := http.NewRequest(tc.method, tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if isTaskReportPost(request) != tc.allowed {
			t.Errorf("report route %s %s", tc.method, tc.path)
		}
	}
}

func TestWorkerProjectProgressWithoutRun(t *testing.T) {
	f := newGovernanceFixture(t)
	token := f.handler.CallerRegistry.Issue(agentgw.CallerIdentity{Role: agentgw.RoleWorker, UserID: "u1", NodeName: "home", RootID: f.root.ID, SessionKey: "worker", ReportOnly: true})
	path := "/local/api/agent/tasks/" + f.taskID
	if rec := f.do(t, http.MethodPost, path+"/messages", token, `{"body":"progress"}`); rec.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPost, path+"/start", token, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
}

func TestManagedChannelReportWithoutRun(t *testing.T) {
	f := newGovernanceFixture(t)
	ch := agentgw.NewSessionChannels("test")
	receipts, err := agentgw.OpenReceipts(t.TempDir() + "/reports.db")
	if err != nil {
		t.Fatal(err)
	}
	defer receipts.Close()
	defer ch.BindWorker(agentgw.CallerIdentity{Role: agentgw.RoleWorker, UserID: "u1", NodeName: "home", RootID: f.root.ID, SessionKey: "session"}, func() int { return 42 }, nil)()
	for _, want := range []int{200, 409} {
		req := httptest.NewRequest(http.MethodPost, "/local/api/agent/tasks/"+f.taskID+"/messages", strings.NewReader(`{"body":"progress"}`))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:7433"
		req.Header.Set(localHeaderName, localHeaderValue)
		req.Header.Set(requestIDHeader, "same-report")
		req.Header.Set("Content-Type", "application/json")
		id, ok := ch.ResolveReport(42)
		if !ok {
			t.Fatal("no project session")
		}
		rec := httptest.NewRecorder()
		serveSessionRequest(rec, req.WithContext(context.WithValue(req.Context(), sessionCallerKey{}, id)), id, receipts, f.router)
		if rec.Code != want {
			t.Fatalf("report got %d want %d: %s", rec.Code, want, rec.Body)
		}
	}
}

// Generic session sends cannot prove a prior request or a target Router.
// Task reports and the separate identity-bound review-reply endpoint do not
// traverse this route.
func TestWorkerCannotSendGenericSessionMessages(t *testing.T) {
	f := newGovernanceFixture(t)
	token := f.handler.CallerRegistry.Issue(agentgw.CallerIdentity{Role: agentgw.RoleWorker, UserID: "u1", NodeName: "home", RootID: f.root.ID, TaskID: f.taskID, SessionKey: "worker"})
	for _, path := range []string{
		"/local/api/agent/sessions/other/messages",
		"/local/api/agent/sessions/other/messages/",
		"/local/api/agent/sessions/other/messages?node=remote&confirm=1",
	} {
		rec := f.do(t, http.MethodPost, path, token, `{"message":"hello","request_id":"forged","sender":{"from_session_key":"other"}}`)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "worker_session_send_denied") {
			t.Fatalf("%s: got %d %s", path, rec.Code, rec.Body)
		}
	}
}
