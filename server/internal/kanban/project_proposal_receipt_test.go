package kanban

import (
	"context"
	"testing"
)

func TestProjectProposalReceipt(t *testing.T) {
	ctx := t.Context()
	f := newLCConsumeFixture(t, "proj_receipt", false)
	task := Task{RootID: f.root, ID: "task_296", Status: StatusPending}
	in := lcDeltaUser("propose", "pilot-296", "r296", "task-"+task.ID)
	in.Source = "pilot"
	msg := f.post(t, in)
	main, ok, err := f.svc.ResolveProjectContext(ctx, f.root, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("binding: %v %v", ok, err)
	}
	store := f.store(t)
	check := func(binding ProjectContext, want string) {
		t.Helper()
		progress := map[string]any{"run_state": "no_current_run"}
		attachProjectProposalReceipt(ctx, store, binding, task, progress)
		if progress["proposal_receipt"] != want {
			t.Fatalf("want %s, got %v", want, progress)
		}
		action, _ := projectTaskAdvice(progress, "", false)
		if (action == "router_capabilities") != (want == "received") {
			t.Fatalf("%s: %s", want, action)
		}
		progress["pending_action"] = true
		if action, _ = projectTaskAdvice(progress, "", false); action != "inspect_action" {
			t.Fatal(action)
		}
	}
	f.post(t, lcDeltaUser("background", "desktop", "other", in.Timeline))
	check(main, "received")
	stale := main
	stale.Revision++
	check(stale, "no_record")
	other := main
	other.ProjectID = "other"
	check(other, "no_record")
	f.agent.inspect = func(context.Context, RouterAgentRequest) { check(main, "consumed") }
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	check(main, "processed")
	if _, created := f.postInput(t, in); created {
		t.Fatal("replay queued a second proposal")
	}
	check(main, "processed")
}

func TestTaskDispatchStatusDistinguishesOldEventFromProposal(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "dispatch-detail", nil)
	main := f.mainBinding(t)
	task := Task{RootID: f.rootID, ID: f.tasks["task-a"], Status: StatusPending}
	_, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: main.RootID, Ref: main.Ref, OwnerID: main.OwnerID, ContextKey: main.ContextKey, Origin: ProjectDialogOriginUser, Source: "pilot", Timeline: "task-" + task.ID, ClientMessageID: "pilot-297", Body: "propose"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.svc.TaskDispatchStatus(ctx, task); got["binding"] != "bound" || got["proposal_receipt"] != "received" || got["run_state"] != "no_current_run" {
		t.Fatalf("bound: %+v", got)
	}
	old, err := f.svc.CreateTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.db.Exec(`INSERT INTO router_events(id,root_id,task_id,kind,instance_key,unique_key,status,created_at,updated_at) VALUES('revt-296',?,?,'escalation','legacy','old-key','pending','now','now')`, f.rootID, old.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := f.svc.TaskDispatchStatus(ctx, old.Task)
	event, _ := got["last_router_event"].(map[string]string)
	if got["binding"] != "unbound" || got["proposal_receipt"] != nil || got["run_state"] != "no_current_run" || event["id"] != "revt-296" {
		t.Fatalf("unbound: %+v", got)
	}
}
