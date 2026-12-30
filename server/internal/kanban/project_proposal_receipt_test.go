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
