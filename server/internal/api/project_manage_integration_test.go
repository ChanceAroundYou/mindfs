package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/mindfs"
)

// Use an actual project tool, its original approval, and the HTTP execution
// path. A task without a Run is the normal case for a planned task edit.
func TestProjectManageOriginalApprovalWithoutRun(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.svc.SetApprovalCreator(explicitProjectApprovals{f.lifecycle})
	f.svc.SetApprovalUserProvider(func() string { return "acct-1" })
	f.svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeShadow, Agent: "claude"})
	f.svc.SetRouterAgent(projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		raw, _ := json.Marshal(map[string]any{"action_seq": 0, "task_id": f.taskID, "management": map[string]any{"op": "update", "edit": map[string]any{"title": "Updated project task"}}})
		for _, tool := range req.Tools {
			if tool.Name == "project_manage" {
				body, err := tool.Handler(ctx, raw)
				if err != nil || !strings.Contains(body, `"state":"approval_requested"`) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("manage: %q: %v", body, err)
				}
				return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "等待批准"}, nil
			}
		}
		return mindfs.RouterAgentResult{}, fmt.Errorf("project_manage missing")
	}))
	rs := f.svc.RouterServiceForRoot(f.root.ID)
	if rs == nil {
		t.Fatal("router missing")
	}
	t.Cleanup(rs.Close)
	ref := projectref.ProjectRef{ProjectID: "manage-http", NodeID: "home", RootID: f.root.ID, RootInstance: "manage-instance", Revision: 1}
	for _, in := range []mindfs.EnsureProjectContextInput{{RootID: f.root.ID, Ref: ref, ContextKey: mindfs.ProjectMainContextKey}, {RootID: f.root.ID, Ref: ref, ContextKey: mindfs.ProjectTaskContextKey(f.taskID), OwnerID: mindfs.ProjectMainContextKey, TaskID: f.taskID}} {
		if _, err := rs.EnsureProjectContext(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: f.root.ID, Ref: ref, Body: "更新任务", Origin: mindfs.ProjectDialogOriginUser, Source: "desktop", Timeline: "main", ClientMessageID: "manage-msg", ReplyID: "manage-reply"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, msg, time.Second); err != nil {
		t.Fatal(err)
	}
	asks, err := f.store.ListOpenPendingAsks(ctx, mindfs.PendingAskFilter{TaskID: f.taskID, Kind: mindfs.PendingAskKindApproval})
	if err != nil || len(asks) != 1 {
		t.Fatalf("approval: %+v %v", asks, err)
	}
	card := asks[0]
	if card.ActionKind != "project.manage" || card.UserID != "acct-1" || !strings.Contains(card.ActionSummary, "update") || !strings.Contains(card.ActionReason, "Updated project task") {
		t.Fatalf("approval did not disclose action: %+v", card)
	}
	before, err := store.GetTask(ctx, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Name == "Updated project task" {
		t.Fatal("edit executed before approval")
	}
	f.httpHandler.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-2")
	code, _ := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, `{"root_id":"root-1","action":"approve"}`, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other account HTTP %d", code)
	}
	after, err := store.GetTask(ctx, f.taskID)
	if err != nil || after.Name != before.Name {
		t.Fatalf("other account changed task: %+v %v", after, err)
	}
	f.httpHandler.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	code, body := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, `{"root_id":"root-1","action":"approve"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("approval HTTP %d %v", code, body)
	}
	final, err := f.store.GetPendingAsk(ctx, card.ID)
	if err != nil || final.Status != mindfs.PendingAskStatusExecuted || final.ExecutionResult["action_id"] != card.ActionPayload["action_id"] || final.ExecutionResult["run_id"] != "" {
		t.Fatalf("receipt: %+v %v", final, err)
	}
	after, err = store.GetTask(ctx, f.taskID)
	if err != nil || after.Name != "Updated project task" {
		t.Fatalf("edit: %+v %v", after, err)
	}
}
