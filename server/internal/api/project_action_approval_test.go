package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/mindfs"
)

func lcApprovalRequest(t *testing.T, f *pendingAskAnswerFixture) mindfs.TaskApprovalRequest {
	t.Helper()
	return lcApprovalRequestForScope(t, f, "start_workflow")
}

func lcApprovalRequestForScope(t *testing.T, f *pendingAskAnswerFixture, scope string) mindfs.TaskApprovalRequest {
	t.Helper()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	seq := 0
	req := mindfs.ProjectActionRequest{ActionID: "pact-1", RequestID: mindfs.ProjectActionIntentRequestID("pact-1"), Scope: scope, ActorID: "acct-1", TaskID: f.taskID, ActionSeq: &seq, GraphDigest: "graph-1", CutoverGeneration: 2}
	ref := projectref.ProjectRef{ProjectID: "project", NodeID: "home", RootID: f.root.ID, RootInstance: "instance", Revision: 1}
	saved, err := mindfs.NewProjectOwnership(store, "home", nil).RequestProjectActionAuthorization(context.Background(), ref, req)
	if !errors.Is(err, mindfs.ErrProjectPrimaryUnavailable) {
		t.Fatalf("offline intent: %v", err)
	}
	return mindfs.TaskApprovalRequest{UserID: req.ActorID, OriginNode: ref.NodeID, OriginRootID: ref.RootID, OriginTaskID: req.TaskID, TargetNode: ref.NodeID, TargetRootID: ref.RootID, ActionKind: "project." + scope, Summary: "启动工作流", DecisionID: req.RequestID,
		Payload:      map[string]any{"request_id": req.RequestID, "action_id": req.ActionID},
		Precondition: map[string]any{"intent_hash": saved.PayloadHash, "graph_digest": req.GraphDigest, "cutover_generation": "2", "snapshot_hash": fmt.Sprintf("%x", sha256.Sum256([]byte(`{"version":1}`)))}}
}

type lcApprovalCounter struct {
	calls   int
	claimed mindfs.PendingAsk
	err     error
	result  *mindfs.ProjectActionSubmitResult
}

func (c *lcApprovalCounter) ResumeApprovedProjectAction(_ context.Context, a mindfs.PendingAsk) (mindfs.ProjectActionSubmitResult, error) {
	c.calls++
	c.claimed = a
	if c.result != nil {
		return *c.result, c.err
	}
	return mindfs.ProjectActionSubmitResult{ActionID: "pact-1", State: mindfs.ProjectActionSubmitStarted, Recorded: true, Started: true, RunID: "run-1"}, c.err
}

func TestLCProjectActionApproval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		status mindfs.PendingAskStatus
		calls  int
	}{
		{"approve", 200, mindfs.PendingAskStatusExecuted, 1},
		{"reject", 200, mindfs.PendingAskStatusRejected, 0},
		{"expired", 410, mindfs.PendingAskStatusExpired, 0},
		{"wrong user", 404, mindfs.PendingAskStatusPending, 0},
		{"unknown", 200, mindfs.PendingAskStatusExecutionUnknown, 1},
		{"unwired", 503, mindfs.PendingAskStatusFailed, 0},
		{"ordinary", 200, mindfs.PendingAskStatusExecuted, 0},
		{"wrong node ID", 409, mindfs.PendingAskStatusFailed, 0},
		{"target", 409, mindfs.PendingAskStatusFailed, 0},
		{"task", 409, mindfs.PendingAskStatusFailed, 0},
		{"request", 409, mindfs.PendingAskStatusFailed, 0},
		{"action", 409, mindfs.PendingAskStatusFailed, 0},
		{"self certification", 409, mindfs.PendingAskStatusFailed, 0},
		{"intent_hash", 409, mindfs.PendingAskStatusFailed, 0},
		{"graph_digest", 409, mindfs.PendingAskStatusFailed, 0},
		{"snapshot_hash", 409, mindfs.PendingAskStatusFailed, 0},
		{"cutover_generation", 409, mindfs.PendingAskStatusFailed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			counter := &lcApprovalCounter{}
			lcSetApprovalPort(t, f, counter, tc.name)
			gateway := 0
			router, err := agentgw.NewRouter(agentgw.RouterConfig{LocalNodeName: "home", LocalControlPlane: func(context.Context, string, string, string, []byte) (agentgw.Response, error) {
				gateway++
				return agentgw.Response{StatusCode: 204}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			f.httpHandler.AgentRouter = router
			if tc.name == "wrong node ID" {
				f.httpHandler.NodeID = "other-node"
				f.httpHandler.NodeName = "home"
			}
			ask := lcCreateApproval(t, f, counter, tc.name)
			lcCheckApproval(t, f, ask, tc.name, tc.code, tc.status)
			wantGateway := 0
			if tc.name == "ordinary" {
				wantGateway = 1
			}
			if counter.calls != tc.calls || gateway != wantGateway {
				t.Fatalf("resume=%d gateway=%d", counter.calls, gateway)
			}
			if tc.calls > 0 {
				a := counter.claimed
				if a.ID != ask.ID || a.Status != mindfs.PendingAskStatusExecuting || a.ExecutionClaimToken == "" || a.DecidedUserID != "acct-1" || a.DecidedBy != mindfs.PendingAskActorUser || a.ActionPrecondition["snapshot_hash"] != ask.ActionPrecondition["snapshot_hash"] {
					t.Fatal("resume did not receive the claimed user decision")
				}
			}
		})
	}
}

func lcCreateApproval(t *testing.T, f *pendingAskAnswerFixture, c *lcApprovalCounter, name string) mindfs.PendingAsk {
	t.Helper()
	ctx := context.Background()
	in := lcApprovalRequest(t, f)
	var expiry *time.Time
	switch name {
	case "ordinary":
		in.ActionKind = "session.delete"
		in.Payload = map[string]any{"session_key": "s"}
		in.Precondition = nil
		in.DecisionID = "ordinary"
	case "expired":
		past := time.Now().Add(-time.Hour)
		expiry = &past
	case "unknown":
		c.err = fmt.Errorf("receipt: %w", mindfs.ErrProjectActionSubmitUnknown)
	case "target":
		in.TargetNode = "remote"
	case "task":
		other, err := f.svc.CreateTask(ctx, mindfs.CreateTaskInput{RootID: f.root.ID})
		if err != nil {
			t.Fatal(err)
		}
		in.OriginTaskID = other.Task.ID
	case "request":
		in.Payload["request_id"] = "other"
	case "action":
		in.Payload["action_id"] = "other"
	case "self certification":
		in.Payload["authorized"] = true
	case "intent_hash", "graph_digest", "snapshot_hash", "cutover_generation":
		in.Precondition[name] = "bad"
	}
	ask, err := f.lifecycle.CreateTaskApprovalWithID(ctx, in, "project", expiry)
	if err != nil {
		t.Fatal(err)
	}
	if name == "wrong user" {
		f.httpHandler.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-2")
	}
	return ask
}

func lcCheckApproval(t *testing.T, f *pendingAskAnswerFixture, ask mindfs.PendingAsk, name string, want int, status mindfs.PendingAskStatus) {
	t.Helper()
	action := "approve"
	if name == "reject" {
		action = "reject"
	}
	code, body := postPendingAskAnswer(t, f.handler, ask.TaskID, ask.ID, `{"root_id":"root-1","action":"`+action+`"}`, nil)
	if code != want || name == "unwired" && body["code"] != "project_action_resume_unavailable" {
		t.Fatalf("HTTP %d %v", code, body)
	}
	r := httptest.NewRequest("POST", "/api/pending-asks/"+ask.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"approve"}`))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	replay := 409
	if name == "wrong user" {
		replay = 404
	}
	if w.Code != replay {
		t.Fatalf("global replay: %d %s", w.Code, w.Body)
	}
	final, err := f.store.GetPendingAsk(context.Background(), ask.ID)
	if err != nil || final.Status != status {
		t.Fatalf("status=%s error=%s err=%v", final.Status, final.ExecutionError, err)
	}
	if name == "approve" && final.ExecutionResult["run_id"] != "run-1" {
		t.Fatal("missing run receipt")
	}
	if name == "unknown" && (final.ExecutionClaimToken == "" || final.ExecutionUnknownReason == "") {
		t.Fatal("unknown receipt lost claim or reason")
	}
}

func lcSetApprovalPort(t *testing.T, f *pendingAskAnswerFixture, counter *lcApprovalCounter, name string) {
	t.Helper()
	old := projectApprovalPort
	t.Cleanup(func() { projectApprovalPort = old })
	projectApprovalPort = func(svc *mindfs.Service) projectApprovalResumer {
		if svc != f.svc || name == "ordinary" {
			t.Fatal("unexpected service lookup")
		}
		if name == "unwired" {
			return nil
		}
		return counter
	}
}

func TestProjectCloseoutApprovalHTTP(t *testing.T) {
	for _, scope := range []string{"manage", "record_acceptance", "complete_task", "archive_task", "request_repair"} {
		t.Run(scope, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			result := mindfs.ProjectActionSubmitResult{ActionID: "pact-1", RunID: "run-1", State: mindfs.ProjectActionSubmitProcessed, Processed: true}
			counter := &lcApprovalCounter{result: &result}
			lcSetApprovalPort(t, f, counter, scope)
			in := lcApprovalRequestForScope(t, f, scope)
			ask, err := f.lifecycle.CreateTaskApprovalWithID(context.Background(), in, "project", nil)
			if err != nil {
				t.Fatal(err)
			}
			var code int
			var body any
			if scope == "request_repair" {
				request := httptest.NewRequest("POST", "/api/pending-asks/"+ask.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"approve"}`))
				request.Header.Set("Sec-Fetch-Site", "same-origin")
				response := httptest.NewRecorder()
				f.handler.ServeHTTP(response, request)
				code, body = response.Code, response.Body.String()
			} else {
				code, body = postPendingAskAnswer(t, f.handler, ask.TaskID, ask.ID, `{"root_id":"root-1","action":"approve"}`, nil)
			}
			if code != 200 || counter.calls != 1 {
				t.Fatalf("HTTP %d body=%v calls=%d", code, body, counter.calls)
			}
			final, err := f.store.GetPendingAsk(context.Background(), ask.ID)
			if err != nil || final.Status != mindfs.PendingAskStatusExecuted {
				t.Fatalf("final=%+v err=%v", final, err)
			}
			receipt := final.ExecutionResult
			if receipt["action_id"] != "pact-1" || receipt["run_id"] != "run-1" || receipt["state"] != "processed" || receipt["processed"] != true || receipt["started"] != false {
				t.Fatalf("receipt=%v", receipt)
			}
		})
	}
}

func TestProjectApprovalScopeAndResultIsolation(t *testing.T) {
	for _, scope := range []string{"start_workflow", "record_acceptance", "complete_task", "archive_task", "request_repair"} {
		t.Run(scope, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			in := lcApprovalRequestForScope(t, f, scope)
			ask, err := f.lifecycle.CreateTaskApprovalWithID(context.Background(), in, "project", nil)
			if err != nil {
				t.Fatal(err)
			}
			store, err := f.svc.TaskStoreForRoot(f.root.ID)
			if err != nil {
				t.Fatal(err)
			}
			intent, found, err := mindfs.NewProjectOwnership(store, "home", nil).ProjectActionIntent(context.Background(), in.DecisionID)
			if err != nil || !found {
				t.Fatalf("intent found=%v err=%v", found, err)
			}
			if !matchesProjectIntent(ask, intent, "home") {
				t.Fatal("matching intent rejected")
			}
			for _, other := range []string{"start_workflow", "record_acceptance", "complete_task", "archive_task", "request_repair"} {
				if other == scope {
					continue
				}
				wrong := intent
				wrong.Scope = other
				if matchesProjectIntent(ask, wrong, "home") {
					t.Fatalf("accepted scope %s", other)
				}
			}
		})
	}
	if isProjectApproval("project.unknown") || isProjectApproval("project.start_workflow.extra") {
		t.Fatal("unknown project action accepted")
	}
}

func TestProjectCloseoutApprovalRejectsWrongResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result mindfs.ProjectActionSubmitResult
	}{
		{"started", mindfs.ProjectActionSubmitResult{ActionID: "pact-1", RunID: "run-1", State: mindfs.ProjectActionSubmitProcessed, Processed: true, Started: true}},
		{"not processed", mindfs.ProjectActionSubmitResult{ActionID: "pact-1", RunID: "run-1", State: mindfs.ProjectActionSubmitProcessed}},
		{"wrong state", mindfs.ProjectActionSubmitResult{ActionID: "pact-1", RunID: "run-1", State: mindfs.ProjectActionSubmitStarted, Processed: true}},
		{"wrong action", mindfs.ProjectActionSubmitResult{ActionID: "other", RunID: "run-1", State: mindfs.ProjectActionSubmitProcessed, Processed: true}},
		{"wrong action without run", mindfs.ProjectActionSubmitResult{ActionID: "other", State: mindfs.ProjectActionSubmitProcessed, Processed: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			counter := &lcApprovalCounter{result: &tc.result}
			lcSetApprovalPort(t, f, counter, tc.name)
			in := lcApprovalRequestForScope(t, f, "complete_task")
			ask, err := f.lifecycle.CreateTaskApprovalWithID(context.Background(), in, "project", nil)
			if err != nil {
				t.Fatal(err)
			}
			code, body := postPendingAskAnswer(t, f.handler, ask.TaskID, ask.ID, `{"root_id":"root-1","action":"approve"}`, nil)
			if code != 200 || counter.calls != 1 {
				t.Fatalf("HTTP %d body=%v calls=%d", code, body, counter.calls)
			}
			final, err := f.store.GetPendingAsk(context.Background(), ask.ID)
			if err != nil || final.Status != mindfs.PendingAskStatusExecutionUnknown {
				t.Fatalf("final=%+v err=%v", final, err)
			}
		})
	}
}

func TestProjectApprovalWithoutRunIsLimitedToCloseout(t *testing.T) {
	for _, tc := range []struct {
		scope string
		want  mindfs.PendingAskStatus
	}{
		{"manage", mindfs.PendingAskStatusExecuted},
		{"review", mindfs.PendingAskStatusExecuted},
		{"record_acceptance", mindfs.PendingAskStatusExecuted},
		{"complete_task", mindfs.PendingAskStatusExecuted},
		{"archive_task", mindfs.PendingAskStatusExecuted},
		{"request_repair", mindfs.PendingAskStatusExecutionUnknown},
		{"control_node", mindfs.PendingAskStatusExecutionUnknown},
		{"schedule_check", mindfs.PendingAskStatusExecutionUnknown},
		{"control_run", mindfs.PendingAskStatusExecutionUnknown},
		{"start_workflow", mindfs.PendingAskStatusExecutionUnknown},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			result := mindfs.ProjectActionSubmitResult{ActionID: "pact-1", State: mindfs.ProjectActionSubmitProcessed, Processed: true}
			counter := &lcApprovalCounter{result: &result}
			lcSetApprovalPort(t, f, counter, tc.scope)
			in := lcApprovalRequestForScope(t, f, tc.scope)
			ask, err := f.lifecycle.CreateTaskApprovalWithID(context.Background(), in, "project", nil)
			if err != nil {
				t.Fatal(err)
			}
			code, body := postPendingAskAnswer(t, f.handler, ask.TaskID, ask.ID, `{"root_id":"root-1","action":"approve"}`, nil)
			if code != 200 || counter.calls != 1 {
				t.Fatalf("HTTP %d body=%v calls=%d", code, body, counter.calls)
			}
			final, err := f.store.GetPendingAsk(context.Background(), ask.ID)
			if err != nil || final.Status != tc.want {
				t.Fatalf("status=%s want=%s err=%v", final.Status, tc.want, err)
			}
		})
	}
}
