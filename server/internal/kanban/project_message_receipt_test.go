package kanban

import "testing"

func TestProjectMessageReceipt(t *testing.T) {
	ctx := t.Context()
	f := newLCConsumeFixture(t, "proj_receipt", false)
	input := lcDeltaUser("核实一下", "a", "", "project-main")
	input.Source = "workspace"
	msg := f.post(t, input)
	_, err := f.svc.RunProjectDialogTurn(ctx, msg, 0)
	must(t, err, "reply")
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	s, err := f.svc.taskStore(f.root)
	must(t, err, "store")
	out := map[string]any{}
	must(t, projectMessageReceipt(ctx, f.svc, s, b, "dialog:"+msg.ID, out), "receipt")
	if out["reply_recorded"] != true || out["user_delivery"] != "unknown" || out["untrusted_reply"] != "reply:"+b.ContextKey {
		t.Fatalf("reply: %v", out)
	}
	b.Revision++
	if projectMessageReceipt(ctx, f.svc, s, b, msg.ID, map[string]any{}) == nil {
		t.Fatal("stale binding")
	}
}

func TestProjectMessageReceiptWake(t *testing.T) {
	ctx := t.Context()
	f := newLCTaskEventFixture(t, "proj_wake_receipt")
	b := f.ensureBinding(t, f.ref)
	msg, _, err := f.postEvent(t, ctx, b, lcTaskEventBatch(f.root, "receipt", TaskWakeEvent{TaskID: "task_a", RunID: "run_a", Reason: "success", Number: 7}))
	must(t, err, "post")
	turn, err := f.rs.runBoundDialogTurn(ctx, b, msg, 0)
	must(t, err, "turn")
	s := f.store(t)
	must(t, confirmProjectTaskEventProcessed(ctx, s, b, msg, turn), "confirm")
	out := map[string]any{}
	must(t, projectMessageReceipt(ctx, f.svc, s, b, msg.ID, out), "wake receipt")
	if out["receipt_state"] != ProjectInboxProcessed || out["user_delivery"] != "unknown" || out["internal_turn_only"] != true || out["reply_recorded"] != false {
		t.Fatalf("wake: %v", out)
	}
}
