package api

import (
	"context"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConcurrentApprovalAcrossBrowserRoutes(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	var calls atomic.Int32
	router, err := agentgw.NewRouter(agentgw.RouterConfig{LocalNodeName: "home", LocalControlPlane: func(context.Context, string, string, string, []byte) (agentgw.Response, error) {
		calls.Add(1)
		return agentgw.Response{StatusCode: 204}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.httpHandler.AgentRouter = router
	a, err := f.lifecycle.CreateTaskApprovalWithID(context.Background(), kanban.TaskApprovalRequest{UserID: "acct-1", OriginNode: "home", OriginRootID: f.root.ID, OriginTaskID: f.taskID, ActionKind: "session.delete", Summary: "delete", Payload: map[string]any{"session_key": "s"}}, "concurrent", nil)
	if err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	start := make(chan struct{})
	for _, path := range []string{"/api/pending-asks/", "/api/tasks/" + f.taskID + "/pending-asks/"} {
		go func() {
			r := httptest.NewRequest("POST", path+a.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"approve"}`))
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			<-start
			f.handler.ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	close(start)
	first, second := <-codes, <-codes
	if !((first == 200 && second == 409) || (first == 409 && second == 200)) || calls.Load() != 1 {
		t.Fatalf("statuses %d,%d calls=%d", first, second, calls.Load())
	}
}

type failedCompletion struct {
	*kanban.PendingAskApprovalLifecycle
}

func (failedCompletion) CompleteTaskApprovalExecution(context.Context, string, kanban.PendingAskExecutionCompletion) (kanban.PendingAsk, error) {
	return kanban.PendingAsk{}, context.DeadlineExceeded
}

func TestApprovalLostCompletionNeverReplays(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ctx := context.Background()
	a, err := f.lifecycle.CreateTaskApprovalWithID(ctx, kanban.TaskApprovalRequest{UserID: "acct-1", OriginNode: "home", OriginRootID: f.root.ID, OriginTaskID: f.taskID, ActionKind: "session.delete", Summary: "delete", Payload: map[string]any{"session_key": "s"}}, "lost-completion", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.lifecycle.DecideTaskApproval(ctx, a.ID, kanban.PendingAskDecisionInput{Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.httpHandler.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{LocalNodeName: "home", LocalControlPlane: func(context.Context, string, string, string, []byte) (agentgw.Response, error) {
		calls++
		return agentgw.Response{StatusCode: 204}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	final, err := f.httpHandler.executePendingAction(ctx, failedCompletion{f.lifecycle}, a, "acct-1")
	if err != nil || final.Status != kanban.PendingAskStatusExecutionUnknown {
		t.Fatalf("status=%s err=%v", final.Status, err)
	}
	if _, err = f.httpHandler.executePendingAction(ctx, f.lifecycle, a, "acct-1"); err == nil || calls != 1 {
		t.Fatalf("retry err=%v calls=%d", err, calls)
	}
}
