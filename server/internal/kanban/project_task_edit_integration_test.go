package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestProjectTaskEditRevisionFreezesActionAndRejectsOldApproval(t *testing.T) {
	ctx := context.Background()
	var fx *lcDialogActionFixture
	fx = newLCDialogActionFixture(t, "project-task-edit-revision", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		args := map[string]any{
			"action_seq": 0, "task_id": fx.tasks["task-a"],
			"graph": map[string]any{"nodes": []any{map[string]any{
				"id": "worker", "name": "Worker", "kind": NodeKindAgent,
				"params": map[string]any{"prompt": "perform the user request"},
			}}},
		}
		_, err = lcInvokeActionTool(ctx, tool, args)
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, err
	})
	fx.switchTaskToProject(t, "task-a")
	pilot := fx.registerPilot(t, "task-a", 2)
	approval := NewPendingAskApprovalLifecycle(fx.svc, func() string { return pilot.ActorID })
	fx.svc.SetApprovalCreator(approval)
	fx.svc.SetApprovalUserProvider(func() string { return pilot.ActorID })
	task, err := fx.store.GetTask(ctx, fx.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	goal, title := "deliver the changed goal", "edited card title"
	acceptance := []string{"required output exists"}
	edit := projectTaskEdit{Title: &title, Goal: &goal, Acceptance: &acceptance}
	stamp, err := projectTaskEditStamp(ctx, fx.store, task, nil, edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, fx.store, task, nil, edit, stamp); err != nil {
		t.Fatal(err)
	}
	msg := fx.postMessage(t, "edit-launch", "the original user instruction")
	fx.serveProjectDialog(t, msg)
	ask := mustResumeAsk(t, fx, msg.ID)
	snap, err := loadProjectActionSnapshot(ctx, fx.store, ask.DecisionID)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := decodeProjectActionPayload(snap.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if payload.EditRevision != 1 || payload.Goal != goal || len(payload.Acceptance) != 1 || payload.Acceptance[0] != acceptance[0] {
		t.Fatalf("frozen task plan = %+v", payload)
	}
	if !strings.Contains(payload.WorkflowVersion.Graph.Nodes[0].Params["prompt"].(string), goal) || !strings.Contains(payload.WorkflowVersion.Graph.Nodes[0].Params["prompt"].(string), acceptance[0]) {
		t.Fatal("edited goal and acceptance did not reach the worker prompt")
	}
	var original string
	if err := fx.store.db.QueryRowContext(ctx, `SELECT body FROM project_dialog_messages WHERE id=?`, msg.ID).Scan(&original); err != nil || original != "the original user instruction" {
		t.Fatalf("original user text changed: %q err=%v", original, err)
	}
	latest, err := fx.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	newTitle := "revised after frozen proposal"
	edit2 := projectTaskEdit{Title: &newTitle}
	stamp, err = projectTaskEditStamp(ctx, fx.store, latest, nil, edit2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, fx.store, latest, nil, edit2, stamp); err != nil {
		t.Fatal(err)
	}
	claimed := claimResume(t, approval, ask)
	if _, err := fx.svc.ResumeApprovedProjectAction(ctx, claimed); !errors.Is(err, errProjectTaskEditStale) {
		t.Fatalf("old approval error = %v, want stale edit rejection", err)
	}
	runs, err := fx.store.ListRunflowsForTask(ctx, task.ID)
	if err != nil || len(runs) != 0 {
		t.Fatalf("stale approval affected task: runs=%d err=%v", len(runs), err)
	}
}

func TestProjectTaskEditEffectAndManagementReceiptCommitTogether(t *testing.T) {
	f := newLCDialogActionFixture(t, "project-task-edit-receipt", nil)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	title := "receipt title"
	edit := projectTaskEdit{Title: &title}
	stamp, err := projectTaskEditStamp(ctx, f.store, task, nil, edit)
	if err != nil {
		t.Fatal(err)
	}
	effect := projectEffect{action: "edit-receipt-1", task: task.ID, kind: "manage"}
	ctx = context.WithValue(ctx, projectEffectKey{}, effect)
	if _, err := applyProjectTaskEdit(ctx, f.store, task, nil, edit, stamp); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"project-effect:" + effect.action, "management:" + effect.action} {
		var payload string
		if err := f.store.db.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE id=? AND task_id=?`, id, task.ID).Scan(&payload); err != nil {
			t.Fatalf("missing atomic receipt %s: %v", id, err)
		}
		if id == "management:"+effect.action {
			var receipt struct {
				Result struct {
					Revision int64  `json:"revision"`
					Title    string `json:"title"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(payload), &receipt); err != nil || receipt.Result.Revision != 1 || receipt.Result.Title != title {
				t.Fatalf("edit receipt = %+v err=%v", receipt, err)
			}
		}
	}
}

func TestProjectTaskEditDependenciesBlockLaunchUntilSuccess(t *testing.T) {
	f := newLCDialogActionFixture(t, "project-task-edit-dependency", nil)
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	deps := []string{f.tasks["task-b"]}
	edit := projectTaskEdit{DependsOn: &deps}
	stamp, err := projectTaskEditStamp(ctx, f.store, task, nil, edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, f.store, task, nil, edit, stamp); err != nil {
		t.Fatal(err)
	}
	if err := checkProjectTaskDependenciesReady(ctx, f.store, task); err == nil {
		t.Fatal("pending dependency allowed launch")
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET status=? WHERE id=?`, StatusSuccess, f.tasks["task-b"]); err != nil {
		t.Fatal(err)
	}
	if err := checkProjectTaskDependenciesReady(ctx, f.store, task); err != nil {
		t.Fatalf("completed dependency blocked launch: %v", err)
	}
}

func TestProjectEditPreservesOriginalReviewVersion(t *testing.T) {
	task := Task{ID: "original", Name: "original title"}
	origin := projectReviewOrigin{Input: "original goal"}
	old := projectIntakeDigest([]any{task.ID, task.Name, task.WorktreePath, task.WorktreeRootID, "latest"})
	digest := func(e projectTaskEditState) string {
		return projectReviewInputsDigest(task, "latest", origin.withTaskEdit(e), nil, nil)
	}
	if digest(projectTaskEditState{}) != old {
		t.Fatal("unmodified card invalidates previous review")
	}
	edit := projectTaskEditState{Revision: 1, Goal: "edited goal", Acceptance: []string{"new criterion"}}
	if digest(edit) == old || !origin.withTaskEdit(edit).containsRequirement("latest", "new criterion") || origin.containsRequirement("latest", "new criterion") {
		t.Fatal("edited acceptance not scoped to this revision")
	}
}
