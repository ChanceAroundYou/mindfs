package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
)

type projectApprovalModelFunc func(context.Context, kanban.RouterAgentRequest) (kanban.RouterAgentResult, error)

func (f projectApprovalModelFunc) RunRouterTurn(ctx context.Context, req kanban.RouterAgentRequest) (kanban.RouterAgentResult, error) {
	return f(ctx, req)
}

func (projectApprovalModelFunc) CloseRouterSession(context.Context, string, string) error {
	return nil
}

// The original card comes from the real Router tool. The approval route then
// calls the real Kanban service, which launches the frozen graph without a model turn.
func TestProjectApprovalHTTPStartsOriginalRunOnce(t *testing.T) {
	for _, adapter := range []string{"claude", "codex"} {
		t.Run(adapter, func(t *testing.T) { testProjectApprovalHTTP(t, adapter, "direct") })
	}
}
func TestProjectApprovalRecoveryStartsOriginalRunOnce(t *testing.T) {
	testProjectApprovalHTTP(t, "claude", "startup")
}

func TestProjectApprovalRetryStartsOriginalRunOnce(t *testing.T) {
	testProjectApprovalHTTP(t, "codex", "retry")
}

func testProjectApprovalHTTP(t *testing.T, adapter, recovery string) {
	f := newPendingAskAnswerFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.svc.SetApprovalCreator(f.lifecycle)
	f.svc.SetApprovalUserProvider(func() string { return "acct-1" })
	f.svc.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeShadow, Agent: adapter})
	var turns atomic.Int32
	f.svc.SetRouterAgent(projectApprovalModelFunc(func(ctx context.Context, req kanban.RouterAgentRequest) (kanban.RouterAgentResult, error) {
		turns.Add(1)
		for _, tool := range req.Tools {
			if tool.Name != "router_start_runflow" {
				continue
			}
			args := fmt.Sprintf(`{"action_seq":0,"task_id":%q,"graph":{"nodes":[{"id":"notify","kind":"notify","params":{"message":"frozen approval graph"}}]}}`, f.taskID)
			if body, err := tool.Handler(ctx, []byte(args)); err != nil || !strings.Contains(body, `"state":"approval_requested"`) {
				return kanban.RouterAgentResult{}, fmt.Errorf("tool must require approval, got %v", err)
			}
			return kanban.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "等待批准"}, nil
		}
		return kanban.RouterAgentResult{}, errors.New("missing project start tool")
	}))
	rs := f.svc.RouterServiceForRoot(f.root.ID)
	if rs == nil {
		t.Fatal("missing router service")
	}
	t.Cleanup(rs.Close)
	ref := projectref.ProjectRef{ProjectID: "approval-project", NodeID: "home", RootID: f.root.ID, RootInstance: "approval-instance", Revision: 1}
	for _, in := range []kanban.EnsureProjectContextInput{
		{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey},
		{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectTaskContextKey(f.taskID), OwnerID: kanban.ProjectMainContextKey, TaskID: f.taskID},
	} {
		binding, err := rs.EnsureProjectContext(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if in.TaskID == "" {
			continue
		}
		cutover := kanban.ProjectCutoverRequest{RootID: f.root.ID, TaskID: f.taskID, Binding: binding}
		if _, err := store.ProjectCutover().Freeze(ctx, cutover); err != nil {
			t.Fatal(err)
		}
		cutover.ExpectedGeneration = 1
		state, err := store.ProjectCutover().SwitchToProject(ctx, cutover)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.svc.SetProjectDialogActionPilot(&kanban.ProjectDialogActionPilot{
			ActorID: "acct-1", ProjectID: ref.ProjectID, RootID: ref.RootID, RootInstance: ref.RootInstance,
			TaskID: f.taskID, BindingRevision: ref.Revision, CutoverGeneration: state.Generation, ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	msg, _, err := f.svc.PostProjectDialogMessage(ctx, kanban.ProjectDialogMessageInput{
		RootID: f.root.ID, Ref: ref, Body: "准备执行", Origin: kanban.ProjectDialogOriginUser,
		Source: "desktop", Timeline: "main", ClientMessageID: "approval-message", ReplyID: "approval-reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, time.Second); err != nil {
		t.Fatal(err)
	}
	asks, err := f.store.ListOpenPendingAsks(ctx, kanban.PendingAskFilter{TaskID: f.taskID, Kind: kanban.PendingAskKindApproval})
	if err != nil || len(asks) != 1 || asks[0].ActionKind != projectStartApproval {
		t.Fatalf("original approval cards: %+v; %v", asks, err)
	}
	card := asks[0]
	if before, err := store.ListRunflowsForTask(ctx, f.taskID); err != nil || len(before) != 0 {
		t.Fatalf("runs before approval: %d; %v", len(before), err)
	}
	const answer = `{"root_id":"root-1","action":"approve"}`
	if recovery == "retry" {
		if _, err := f.lifecycle.DecideTaskApproval(ctx, card.ID, kanban.PendingAskDecisionInput{Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1"}); err != nil {
			t.Fatal(err)
		}
		if code, _ := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, `{"root_id":"root-1","action":"approve","note":"amended"}`, nil); code != http.StatusConflict {
			t.Fatalf("changed approval note accepted: %d", code)
		}
	}
	if recovery == "startup" {
		if _, err := f.lifecycle.DecideTaskApproval(ctx, card.ID, kanban.PendingAskDecisionInput{Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1"}); err != nil {
			t.Fatal(err)
		}
		if err := f.httpHandler.RecoverApprovedProjectActions(ctx, f.lifecycle, "acct-1"); err != nil {
			t.Fatal(err)
		}
		if err := f.httpHandler.RecoverApprovedProjectActions(ctx, f.lifecycle, "acct-1"); err != nil {
			t.Fatal(err)
		}
	} else if code, body := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, answer, nil); code != http.StatusOK {
		t.Fatalf("approve: HTTP %d %v", code, body)
	}
	final, err := f.store.GetPendingAsk(ctx, card.ID)
	if err != nil || final.Status != kanban.PendingAskStatusExecuted {
		t.Fatalf("receipt status=%s error=%q err=%v", final.Status, final.ExecutionError, err)
	}
	runID, _ := final.ExecutionResult["run_id"].(string)
	if runID == "" || final.ExecutionResult["action_id"] != card.ActionPayload["action_id"] ||
		final.DecisionID != card.DecisionID || final.ExecutionResult["started"] != true {
		t.Fatalf("receipt does not identify original action: %+v", final.ExecutionResult)
	}
	if code, body := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, answer, nil); code != http.StatusConflict {
		t.Fatalf("repeat task approval: HTTP %d %v", code, body)
	}
	r := httptest.NewRequest("POST", "/api/pending-asks/"+card.ID+"/answer", strings.NewReader(answer))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("replay via global approval: HTTP %d %s", w.Code, w.Body)
	}
	// A fresh service must find the original launch using only persisted evidence.
	reopened := kanban.NewService(singleRootProviderT{root: f.root})
	reopenedStore, err := reopened.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopenedStore.Close() })
	if replay, err := reopened.ResumeApprovedProjectAction(ctx, final); err != nil || !replay.Started || replay.RunID != runID {
		t.Fatalf("resume replay: %+v; %v", replay, err)
	}
	runs, err := reopenedStore.ListRunflowsForTask(ctx, f.taskID)
	if err != nil || len(runs) != 1 || runs[0].ID != runID || runs[0].GraphHash != card.ActionPrecondition["graph_digest"] {
		t.Fatalf("expected exactly one run of frozen graph: %+v; %v", runs, err)
	}
	if got := turns.Load(); got != 1 {
		t.Fatalf("model turns = %d, want 1", got)
	}
}
