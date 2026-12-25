package kanban

import (
	"errors"
	"testing"
)

func TestLCProjectDialogAdmissionBinding(t *testing.T) {
	ctx := t.Context()
	f := newLCConsumeFixture(t, "proj_admission", false)
	in := lcDeltaUser("换绑前的请求", "before", "r0", "main")
	in.RootID, in.Ref = f.root, f.ref
	first := f.post(t, in)
	newer := f.ref
	newer.Revision++
	if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.root, Ref: newer, ContextKey: first.ContextKey}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"old_retransmit", "old_request", "wrong_instance", "wrong_node", "wrong_root", "wrong_owner"} {
		t.Run(kind, func(t *testing.T) {
			bad := in
			if kind != "old_retransmit" {
				bad.ClientMessageID, bad.ReplyID = kind, "r-"+kind
			}
			switch kind {
			case "wrong_instance":
				bad.Ref = newer
				bad.Ref.RootInstance = "elsewhere"
			case "wrong_node":
				bad.Ref = newer
				bad.Ref.NodeID = "elsewhere"
			case "wrong_root":
				bad.Ref = newer
				bad.Ref.RootID = "other"
			case "wrong_owner":
				bad.Ref = newer
				bad.OwnerID = "other"
			}
			msg, queued, err := f.svc.PostProjectDialogMessage(ctx, bad)
			if !errors.Is(err, ErrProjectInboxTargetMismatch) || queued || msg.ID != "" {
				t.Fatalf("unexpected admission id=%s queued=%t err=%v", msg.ID, queued, err)
			}
		})
	}
	rows, err := f.svc.ProjectDialogMessages(ctx, f.root, f.ref.ProjectID, first.ContextKey)
	if err != nil || len(rows) != 1 || rows[0].ID != first.ID || len(lcConsumePending(t, f, ctx)) != 1 {
		t.Fatalf("stale requests mutated dialog: %d rows err=%v", len(rows), err)
	}
	if r := f.getReceipt(t, ctx, first.ID); r.BindingVersion != f.ref.Revision || r.State != ProjectInboxReceived {
		t.Fatalf("changed old receipt=%+v", r)
	}
	in.Ref = newer
	in.ClientMessageID, in.ReplyID = "fresh", "r-fresh"
	m, queued, err := f.svc.PostProjectDialogMessage(ctx, in)
	if err != nil || !queued || f.getReceipt(t, ctx, m.ID).BindingVersion != newer.Revision {
		t.Fatalf("fresh request: queued=%v err=%v", queued, err)
	}
}
