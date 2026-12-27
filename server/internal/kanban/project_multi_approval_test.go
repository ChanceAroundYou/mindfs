package kanban

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestProjectMultiApprovalIsolation(t *testing.T) {
	ctx := context.Background()
	var fx *lcDialogActionFixture
	target := "task-a"
	fx = newLCDialogActionFixture(t, "project_multi_approval", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		reply, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks[target], "graph-"+target))
		if err != nil {
			return RouterAgentResult{}, err
		}
		if reply.State != "approval_requested" || reply.Started {
			t.Fatalf("%s proposal: %+v", target, reply)
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	user := func() string { return "operator" }
	life := NewPendingAskApprovalLifecycle(fx.svc, user)
	fx.svc.SetApprovalCreator(life)
	fx.svc.SetApprovalUserProvider(user)
	for _, label := range []string{"task-a", "task-b"} {
		fx.switchTaskToProject(t, label)
		if _, err := fx.svc.ProjectPilotRegister(ctx, fx.rootID, fx.tasks[label], 2, user(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	msgA := fx.postAndServe(t, "multi-a", "start a")
	target = "task-b"
	msgB := fx.postAndServe(t, "multi-b", "start b")
	a, b := mustResumeAsk(t, fx, msgA.ID), mustResumeAsk(t, fx, msgB.ID)
	if a.ID == b.ID || a.TaskID != fx.tasks["task-a"] || b.TaskID != fx.tasks["task-b"] {
		t.Fatalf("approval identity: %+v %+v", a, b)
	}
	a = claimResume(t, life, a)
	b = claimResume(t, life, b)
	// Both approvals have been claimed but neither effect has begun. Repeating
	// migrations here must preserve identity, scope and the exact request data.
	original := make(map[string][][]any)
	for _, query := range []string{
		"SELECT * FROM pending_asks ORDER BY id",
		"SELECT * FROM project_action_snapshots ORDER BY request_id",
		"SELECT * FROM project_dialog_messages ORDER BY id",
		"SELECT * FROM project_inbox_messages ORDER BY request_id",
	} {
		before := projectMigrationRows(t, fx.store.db, query)
		if len(before) < 2 {
			t.Fatalf("%s: expected evidence for both tasks, got %d rows", query, len(before))
		}
		original[query] = before
	}
	for pass := 1; pass <= 2; pass++ {
		if err := MigrateTaskSchemaKeepingLegacyTables(fx.store.db); err != nil {
			t.Fatal(err)
		}
		for query, before := range original {
			if !reflect.DeepEqual(projectMigrationRows(t, fx.store.db, query), before) {
				t.Fatalf("migration pass %d changed %s", pass, query)
			}
		}
	}
	ra, err := fx.svc.ResumeApprovedProjectAction(ctx, a)
	if err != nil || !ra.Started {
		t.Fatalf("start a: %+v %v", ra, err)
	}
	if _, err := fx.svc.ProjectPilotRevoke(ctx, fx.rootID, fx.tasks["task-a"], 2); err != nil {
		t.Fatal(err)
	}
	rb, err := fx.svc.ResumeApprovedProjectAction(ctx, b)
	if err != nil || !rb.Started {
		t.Fatalf("start b: %+v %v", rb, err)
	}
	if ra.RunID == "" || rb.RunID == "" || ra.RunID == rb.RunID {
		t.Fatalf("run identity: %+v %+v", ra, rb)
	}
	for _, item := range []struct{ run, task string }{{ra.RunID, fx.tasks["task-a"]}, {rb.RunID, fx.tasks["task-b"]}} {
		var task string
		if err := fx.store.db.QueryRowContext(ctx, `SELECT task_id FROM runflows WHERE id=?`, item.run).Scan(&task); err != nil || task != item.task {
			t.Fatalf("run %s belongs to %s, want %s: %v", item.run, task, item.task, err)
		}
	}
	restarted := NewService(fx.svc.Roots)
	store, err := restarted.taskStore(fx.rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, item := range []struct {
		ask PendingAsk
		run string
	}{{a, ra.RunID}, {b, rb.RunID}} {
		got, err := restarted.ResumeApprovedProjectAction(ctx, item.ask)
		if err != nil || got.RunID != item.run {
			t.Fatalf("restart replay: %+v %v", got, err)
		}
	}
	if state := fx.mustActionState(t); state.Runflows != 2 {
		t.Fatalf("duplicate runs: %+v", state)
	}
	pa, err := fx.svc.ProjectPilotPreflight(ctx, fx.rootID, fx.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	pb, err := fx.svc.ProjectPilotPreflight(ctx, fx.rootID, fx.tasks["task-b"])
	if err != nil {
		t.Fatal(err)
	}
	if pa.Pilot.Eligible || !pb.Pilot.Eligible {
		t.Fatalf("revocation leaked: %+v %+v", pa.Pilot, pb.Pilot)
	}
}
