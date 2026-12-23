package api

import (
	"context"

	"mindfs/server/internal/kanban"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApprovalRequiresBrowser(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	for _, headers := range []map[string]string{{localHeaderName: localHeaderValue}, {"Origin": "https://other.invalid"}, {"Sec-Fetch-Site": "cross-site"}} {
		ask := f.createApprovalAsk(t, "acct-1")
		code, _ := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID, `{"root_id":"root-1","action":"reject"}`, headers)
		if code != 403 {
			t.Errorf("got %d, want 403", code)
		}
	}
}

func TestGlobalPendingApproval(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ctx := context.Background()
	other := f.createApprovalAsk(t, "other")
	ask, err := f.store.CreatePendingAsk(ctx, kanban.PendingAskCreate{RootID: f.root.ID, Source: kanban.PendingAskSourceActionGate, Kind: kanban.PendingAskKindApproval, UserID: "acct-1", ActionKind: "session.delete", ActionSummary: "删除会话", ActionPayload: map[string]any{"private": "hidden-data"}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/pending-asks", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, ask.ID) || strings.Contains(body, other.ID) || strings.Contains(body, "hidden-data") {
		t.Fatalf("list %d %s", rec.Code, body)
	}
	req := httptest.NewRequest("POST", "/api/pending-asks/"+ask.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"reject"}`))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	got, err := f.store.GetPendingAsk(ctx, ask.ID)
	if rec.Code != 200 || err != nil || got.Status != kanban.PendingAskStatusRejected {
		t.Fatalf("reject %d %s %v %s", rec.Code, rec.Body, err, got.Status)
	}
}

func TestRetiredApprovalRoutes(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	for path, method := range map[string]string{"/api/approvals": "GET", "/api/approvals/id": "GET", "/api/approvals/id/decide": "POST"} {
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestTaskActionCannotDecideUnboundApproval(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	for _, binding := range []struct{ user, root string }{{"", f.root.ID}, {"acct-1", ""}} {
		a, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{TaskID: f.taskID, RootID: binding.root, UserID: binding.user, Kind: kanban.PendingAskKindApproval, Source: kanban.PendingAskSourceActionGate, ActionKind: "session.delete", ActionSummary: "unbound"})
		if binding.user == "" {
			if err == nil {
				t.Fatal("accepted missing owner")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		code, _ := postPendingAskAnswer(t, f.handler, f.taskID, a.ID, `{"root_id":"root-1","action":"approve"}`, nil)
		if code != 404 {
			t.Errorf("unbound action got %d", code)
		}
		after, err := f.store.GetPendingAsk(context.Background(), a.ID)
		if err != nil || after.Status != kanban.PendingAskStatusPending {
			t.Errorf("status=%s err=%v", after.Status, err)
		}
	}
}

func TestGlobalPendingTaskQuestion(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	q := f.createQuestionAsk(t, kanban.PendingAskSourceRouter, "", "")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/pending-asks", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, q.ID) || !strings.Contains(body, "是否继续") || !strings.Contains(body, `"task_number":`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}
func TestPendingApprovalControllerOrigin(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	f.httpHandler.ApprovalPrimaryURL = "https://home.example.org/mindfs"
	for _, tt := range []struct {
		origin string
		want   int
	}{{"https://other.example.org", 403}, {"https://home.example.org:8888", 403}, {"https://home.example.org", 200}} {
		a := f.createApprovalAsk(t, "acct-1")
		code, body := postPendingAskAnswer(t, f.handler, f.taskID, a.ID, `{"root_id":"root-1","action":"reject"}`, map[string]string{"Origin": tt.origin, "Sec-Fetch-Site": "same-site"})
		if code != tt.want {
			t.Errorf("%s: %d %v", tt.origin, code, body)
		}
	}
}
