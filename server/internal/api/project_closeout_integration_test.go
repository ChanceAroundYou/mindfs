package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/mindfs"
)

// Exercise actual model tool calls, original approval cards, HTTP execution and
// durable receipts without substituting a project-action resumer.
func TestProjectCloseoutHTTPOriginalApprovals(t *testing.T) {
	testProjectCloseoutApprovals(t, false, false)
}
func TestProjectCloseoutRecoveryOriginalApprovals(t *testing.T) {
	testProjectCloseoutApprovals(t, true, false)
}
func TestProjectCloseoutRecoveryAfterEffect(t *testing.T) {
	testProjectCloseoutApprovals(t, true, true)
}
func TestProjectRepairHTTPResolvesInterruptedWrite(t *testing.T) {
	testProjectApprovalCycle(t, false, false, "request_repair")
}
func TestProjectReconcileHTTPResolvesInterruptedWrite(t *testing.T) {
	testProjectApprovalCycle(t, false, false, "control_node")
}
func testProjectCloseoutApprovals(t *testing.T, recovery, interrupt bool) {
	testProjectApprovalCycle(t, recovery, interrupt, "")
}
func testProjectApprovalCycle(t *testing.T, recovery, interrupt bool, interruptedKind string) {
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
	const runID = "run-closeout-http"
	var kind string
	f.svc.SetRouterAgent(projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		args := map[string]any{"action_seq": 0, "task_id": f.taskID, "run_id": runID}
		switch kind {
		case "control_node":
			args["operation"] = "reconcile"
			args["node_run_id"] = "node-closeout-http"
			args["instruction"] = "align projection"
		case "request_repair":
			args["node_run_id"] = "node-closeout-http"
			args["instruction"] = "fill the missing result"
		case "record_acceptance":
			args["items"] = []map[string]any{{"text": "verified artifact", "evidence_class": "artifact", "evidence_ref": "result.txt"}}
		case "complete_task":
			args["summary"] = "verified result"
		}
		raw, _ := json.Marshal(args)
		for _, tool := range req.Tools {
			if tool.Name != "project_"+kind {
				continue
			}
			body, err := tool.Handler(ctx, raw)
			if err != nil || !strings.Contains(body, `"state":"approval_requested"`) {
				return mindfs.RouterAgentResult{}, fmt.Errorf("%s tool response %q: %w", kind, body, err)
			}
			return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "等待批准"}, nil
		}
		return mindfs.RouterAgentResult{}, fmt.Errorf("missing tool %s", kind)
	}))
	rs := f.svc.RouterServiceForRoot(f.root.ID)
	if rs == nil {
		t.Fatal("missing router service")
	}
	t.Cleanup(rs.Close)
	ref := projectref.ProjectRef{ProjectID: "closeout-http", NodeID: "home", RootID: f.root.ID, RootInstance: "closeout-instance", Revision: 1}
	for _, in := range []mindfs.EnsureProjectContextInput{
		{RootID: f.root.ID, Ref: ref, ContextKey: mindfs.ProjectMainContextKey},
		{RootID: f.root.ID, Ref: ref, ContextKey: mindfs.ProjectTaskContextKey(f.taskID), OwnerID: mindfs.ProjectMainContextKey, TaskID: f.taskID},
	} {
		binding, err := rs.EnsureProjectContext(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if in.TaskID == "" {
			continue
		}
		state, err := store.ProjectCutover().CurrentOwner(ctx, mindfs.ProjectCutoverQuery{RootID: f.root.ID, TaskID: f.taskID, Binding: binding})
		if err != nil {
			t.Fatal(err)
		}
		if state.Owner != mindfs.ProjectCutoverSideProject {
			t.Fatal("native project not active")
		}
	}
	graph := mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Name: "build", Kind: mindfs.NodeKindAgent}}, Completion: &mindfs.CompletionContract{Requirements: []mindfs.CompletionRequirement{{ID: "build-done", Kind: mindfs.CompletionKindNodeDone, NodeID: "build"}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, &mindfs.Runflow{ID: runID, TaskID: f.taskID, Revision: 1, Graph: graph}); err != nil {
		t.Fatal(err)
	}
	node, claimed, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "node-closeout-http", RunID: runID, NodeID: "build", Status: mindfs.RunflowNodePending})
	if err != nil || !claimed {
		t.Fatalf("claim node: claimed=%v err=%v", claimed, err)
	}
	if err := store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, node, mindfs.RunflowNodeSuccess, map[string]any{"outcome": "done"}, time.Now(), mindfs.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root.RootPath, "result.txt"), []byte("artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	actions := []string{"record_acceptance", "complete_task", "archive_task"}
	if interruptedKind != "" {
		actions = []string{interruptedKind}
		lcSetApprovalPort(t, f, &lcApprovalCounter{err: mindfs.ErrProjectActionSubmitUnknown}, interruptedKind)
	}
	for i, action := range actions {
		kind = action
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: f.root.ID, Ref: ref, Body: "处理当前任务", Origin: mindfs.ProjectDialogOriginUser, Source: "desktop", Timeline: "main", ClientMessageID: fmt.Sprintf("closeout-message-%d", i), ReplyID: fmt.Sprintf("closeout-reply-%d", i)})
		if err != nil {
			t.Fatalf("%s message: %v", action, err)
		}
		if _, err := f.svc.RunProjectDialogTurn(ctx, msg, time.Second); err != nil {
			t.Fatalf("%s turn: %v", action, err)
		}
		asks, err := f.store.ListOpenPendingAsks(ctx, mindfs.PendingAskFilter{TaskID: f.taskID, Kind: mindfs.PendingAskKindApproval})
		if err != nil || len(asks) != 1 || asks[0].ActionKind != "project."+action {
			t.Fatalf("%s original card: %+v %v", action, asks, err)
		}
		card := asks[0]
		if action == "record_acceptance" {
			items, err := store.ListAcceptanceItems(ctx, f.taskID, runID)
			if err != nil || len(items) != 0 {
				t.Fatalf("acceptance before approval: %+v %v", items, err)
			}
		}
		before, err := store.GetTask(ctx, f.taskID)
		if err != nil {
			t.Fatal(err)
		}
		if action == "complete_task" && before.Status == mindfs.StatusSuccess || action == "archive_task" && before.ArchivedAt != "" {
			t.Fatalf("%s applied before approval: %+v", action, before)
		}
		if recovery {
			if _, err := f.lifecycle.DecideTaskApproval(ctx, card.ID, mindfs.PendingAskDecisionInput{Decision: mindfs.PendingAskDecisionApprove, ActorRole: mindfs.PendingAskActorUser, ActorUserID: "acct-1"}); err != nil {
				t.Fatal(err)
			}
			if interrupt && kind == "complete_task" {
				claimed, err := f.lifecycle.ClaimTaskApprovalExecution(ctx, card.ID, "acct-1", "test-executor", "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.svc.ResumeApprovedProjectAction(ctx, claimed); err != nil {
					t.Fatal(err)
				}
				if _, err = f.lifecycle.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "interrupted"); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.httpHandler.RecoverApprovedProjectActions(ctx, f.lifecycle, "acct-1"); err != nil {
				t.Fatal(err)
			}
		} else {
			code, body := postPendingAskAnswer(t, f.handler, f.taskID, card.ID, `{"root_id":"root-1","action":"approve"}`, nil)
			if code != http.StatusOK {
				t.Fatalf("%s approval HTTP %d %v", action, code, body)
			}
		}
		final, err := f.store.GetPendingAsk(ctx, card.ID)
		if interruptedKind != "" {
			if err != nil || final.Status != mindfs.PendingAskStatusFailed {
				t.Fatalf("unstarted write not settled: %v %s %v", err, final.Status, final.ExecutionError)
			}
			continue
		}
		if err != nil || final.Status != mindfs.PendingAskStatusExecuted {
			t.Fatalf("%s card status=%s error=%q err=%v", action, final.Status, final.ExecutionError, err)
		}
		if final.ExecutionResult["action_id"] != card.ActionPayload["action_id"] || final.ExecutionResult["run_id"] != runID || final.ExecutionResult["state"] != string(mindfs.ProjectActionSubmitProcessed) || final.ExecutionResult["processed"] != true || final.ExecutionResult["started"] != false {
			t.Fatalf("%s receipt: %+v", action, final.ExecutionResult)
		}
		task, err := store.GetTask(ctx, f.taskID)
		if err != nil {
			t.Fatal(err)
		}
		switch action {
		case "record_acceptance":
			items, err := store.ListAcceptanceItems(ctx, f.taskID, runID)
			if err != nil || len(items) != 1 || items[0].EvidenceRef != "result.txt" {
				t.Fatalf("acceptance: %+v %v", items, err)
			}
		case "complete_task":
			if task.Status != mindfs.StatusSuccess || task.ArchivedAt != "" {
				t.Fatalf("completion: %+v", task)
			}
		case "archive_task":
			if task.Status != mindfs.StatusSuccess || task.ArchivedAt == "" {
				t.Fatalf("archive: %+v", task)
			}
		}
	}
}
