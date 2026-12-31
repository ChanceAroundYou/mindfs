package mindfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNativeProjectTasksNeedNoRegistration(t *testing.T) {
	f := nativeDialogFixture(t, "native-project", nil)
	ctx := context.Background()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	got := f.svc.ProjectDialogActionPilotStatuses(ctx, f.binds["main"])
	if len(got) != 2 || !got[0].Eligible || !got[1].Eligible {
		t.Fatalf("normal project tasks missing: %+v", got)
	}
	cards, err := f.svc.ListTasks(ctx, f.rootID, ListTasksOptions{})
	if err != nil || len(cards) != 2 || cards[0].ProjectID != f.ref.ProjectID || !cards[0].ProjectManaged || !cards[1].ProjectManaged {
		t.Fatalf("project cards: %+v, %v", cards, err)
	}
	for _, table := range []string{"project_pilot_registration", "project_task_cutover"} {
		exists, err := projectExecTablePresent(ctx, f.store.db, table)
		if err != nil || exists {
			t.Fatalf("obsolete table %s present: %v", table, err)
		}
	}
	if _, err = f.store.db.Exec("UPDATE project_contexts SET root_instance='other' WHERE task_id=?", f.tasks["task-b"]); err != nil {
		t.Fatal(err)
	}
	if f.svc.taskPilot(f.rootID, f.tasks["task-b"]) != nil {
		t.Fatal("stale route survived")
	}
}

func TestNativeMigrationPreservesStopsAndReceipts(t *testing.T) {
	f := nativeDialogFixture(t, "native-migration", nil)
	ctx := t.Context()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	db := f.store.db
	if _, err := db.Exec(historicalRouteDDL + `
 INSERT INTO project_task_cutover SELECT root_id,task_id,project_id,context_key,owner_id,node_id,root_instance,binding_revision,binding_task_id,session_key,owner_side,phase,2,created_at,updated_at FROM project_task_routes;
 DROP VIEW project_task_routes`); err != nil {
		t.Fatal(err)
	}
	if err := ensurePilotRegistration(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_pilot_registration(root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,owner_revision,revoked)
 SELECT root_id,'owner',project_id,root_instance,task_id,binding_revision,generation,0,77,task_id=? FROM project_task_cutover`, f.tasks["task-b"]); err != nil {
		t.Fatal(err)
	}
	for pass := range 3 {
		if pass == 1 {
			// Opening registration on the old version reinstalls its trigger.
			if err := ensurePilotRegistration(ctx, db); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='project_pilot_release_on_archive'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("legacy reopen: %v count=%d", err, count)
			}
		}
		if err := ensureProjectContextSchema(ctx, db); err != nil {
			t.Fatal(err)
		}
		a := f.svc.taskPilot(f.rootID, f.tasks["task-a"])
		if a == nil || a.CutoverGeneration != 2 || a.revision() != -77 {
			t.Fatalf("approval identity changed: %#v", a)
		}
		if b := f.svc.taskPilot(f.rootID, f.tasks["task-b"]); b != nil {
			t.Fatal("resurrected revoked owner")
		}
		var count int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='project_pilot_release_on_archive'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("old trigger after pass %d: %v count=%d", pass, err, count)
		}
		if pass < 2 {
			if _, err := db.Exec("UPDATE project_pilot_registration SET revoked=1-revoked"); err != nil {
				t.Fatal(err)
			}
		}
	}
	id := f.tasks["task-a"]
	if _, err := db.Exec("UPDATE tasks SET status=? WHERE id=?", StatusSuccess, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetTaskArchived(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	var revoked int
	if err := db.QueryRow("SELECT revoked FROM project_pilot_registration WHERE root_id=? AND task_id=?", f.rootID, id).Scan(&revoked); err != nil || revoked != 0 {
		t.Fatalf("archive changed legacy registration: %v revoked=%d", err, revoked)
	}
}

func TestNativeRouteIsolation(t *testing.T) {
	f := nativeDialogFixture(t, "owned", nil)
	ctx := t.Context()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	main := f.binds["main"]
	other := f.ref
	other.ProjectID = "other"
	id := f.tasks["task-b"]
	if _, err := f.store.db.Exec("DELETE FROM project_contexts WHERE task_id=?", id); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{ProjectMainContextKey, ProjectTaskContextKey(id)} {
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.rootID, Ref: other, ContextKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.svc.ProjectDialogActionPilotStatuses(ctx, main); len(got) != 1 || got[0].TaskID != f.tasks["task-a"] {
		t.Fatalf("other project in status: %+v", got)
	}
	for _, filter := range []string{"", id} {
		rows, err := f.store.ListTasks(ctx, ListTasksOptions{projectMain: &main, TaskID: filter, Limit: 1})
		if err != nil || filter == "" && len(rows) != 1 || filter != "" && len(rows) != 0 || len(rows) > 0 && rows[0].ID == id {
			t.Fatalf("task leak: %+v %v", rows, err)
		}
	}
	if _, err := f.store.db.Exec("DELETE FROM project_contexts WHERE project_id=? AND context_key='project-main'", main.ProjectID); err != nil {
		t.Fatal(err)
	}
	task := f.tasks["task-a"]
	if _, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, task); !errors.Is(err, ErrProjectCutoverBindingMismatch) {
		t.Fatalf("fell back to legacy: %v", err)
	}
	if _, err := f.store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{RootID: f.rootID, TaskID: task, Binding: f.binds["task-a"], Side: ProjectCutoverSideLegacy, EffectID: "old"}); !errors.Is(err, ErrProjectCutoverBindingMismatch) {
		t.Fatalf("legacy claim: %v", err)
	}
}
func TestNativeQueueDoesNotRestartStoppedTask(t *testing.T) {
	f := nativeDialogFixture(t, "queue", nil)
	ctx := t.Context()
	a, b := f.tasks["task-a"], f.tasks["task-b"]
	if err := f.svc.SetProjectExecLimit(ctx, f.rootID, f.ref.ProjectID, 1); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateTaskStatus(ctx, a, StatusRunning, false); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateTaskStatus(ctx, b, StatusRunning, false); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatal(err)
	}
	if _, err := f.store.db.Exec(`INSERT INTO project_route_history SELECT root_id,task_id,project_id,root_instance,binding_revision,generation,0,'',0,1 FROM project_task_routes WHERE task_id=?`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.Exec("UPDATE tasks SET status='pending' WHERE id=?", a); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := f.svc.projectExecAdmitQueued(ctx, f.store, f.ref.ProjectID, b, "now"); err != nil || ok {
		t.Fatalf("admitted stopped task: %v %v", ok, err)
	}
	if err := f.store.UpdateTaskStatus(ctx, b, StatusRunning, false); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("direct start: %v", err)
	}
}

func TestNativeProjectObservesWakeAndDueEvents(t *testing.T) {
	f := nativeDialogFixture(t, "native-wake", nil)
	ctx := t.Context()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	for range 2 {
		if err := f.svc.recoverProjectTaskWake(ctx, f.store, "owner", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.store.taskWakeRows(ctx, "owner")
	if err != nil || len(rows) != 2 {
		t.Fatalf("subscriptions=%d err=%v", len(rows), err)
	}
	events := NewRouterStore(f.store.db)
	events.routingRoot = f.rootID
	for _, row := range rows {
		if row.project == nil || row.project.ProjectID != f.ref.ProjectID {
			t.Fatal("wake owner mismatch")
		}
		for _, kind := range []RouterEventKind{RouterEventScheduledCheck, RouterEventRunSettled} {
			if _, _, err := events.InsertEvent(ctx, RouterEvent{RootID: f.rootID, TaskID: row.TaskID, RunID: "run-" + row.TaskID, InstanceKey: "one", Kind: kind, PayloadJSON: `{"due":1}`}); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := events.pendingScopedEvents(ctx, 10, true)
	if err != nil || len(got) != 4 {
		t.Fatalf("events=%d err=%v", len(got), err)
	}
}

func TestNativeMigratedPauseAndTimedReceipt(t *testing.T) {
	f := nativeDialogFixture(t, "native-hold", nil)
	ctx := t.Context()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	db := f.store.db
	a, b := f.tasks["task-a"], f.tasks["task-b"]
	if _, err := db.Exec(historicalRouteDDL + `
 INSERT INTO project_task_cutover SELECT root_id,task_id,project_id,context_key,owner_id,node_id,root_instance,binding_revision,binding_task_id,session_key,owner_side,'frozen',3,created_at,updated_at FROM project_task_routes;
 DROP VIEW project_task_routes`); err != nil {
		t.Fatal(err)
	}
	if err := ensurePilotRegistration(ctx, db); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour).UnixNano()
	if _, err := db.Exec(`INSERT INTO project_pilot_registration(root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,owner_revision,revoked)
 SELECT root_id,'owner',project_id,root_instance,task_id,binding_revision,generation,?,0,task_id=? FROM project_task_cutover`, expiry, b); err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectContextSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RunNow(ctx, MoveInput{RootID: f.rootID, TaskID: b}); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("revocation bypassed: %v", err)
	}
	if _, err := f.svc.RunNow(ctx, MoveInput{RootID: f.rootID, TaskID: a}); err != nil {
		t.Fatal(err)
	}
	p := f.svc.taskPilot(f.rootID, a)
	if p == nil || p.revision() == expiry || !f.svc.projectIntentRevisionMatches(ctx, f.binds["main"], p, expiry) || f.svc.projectIntentRevisionMatches(ctx, f.binds["main"], p, expiry+1) {
		t.Fatalf("historical receipt mismatch: %+v", p)
	}
}
