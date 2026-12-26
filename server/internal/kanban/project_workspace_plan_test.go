package kanban

import (
	"strings"
	"testing"
)

func TestProjectWorkspacePlanAnswerAtomicAndStale(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "workspace_plan")
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	post := func(id string) ProjectDialogMessage { return f.post(t, lcDeltaUser("方向", id, "user:"+id, "main")) }
	msg := post("a")
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatalf("context %v %v", ok, err)
	}
	base, err := store.ProjectPlan(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	target := ProjectInboxTarget{RootID: f.root, ProjectID: msg.ProjectID, SessionKey: c.SessionKey, BindingVersion: c.Revision}
	consume := func(m ProjectDialogMessage) {
		t.Helper()
		_, ok, err := store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: "dialog:" + m.ID, TurnID: "dialog:" + m.ID, Target: target})
		if err != nil || !ok {
			t.Fatalf("consume: %v %v", ok, err)
		}
	}
	consume(msg)
	raw := "好的。\n<project-workspace-plan>\n{\"goal\":\"建设项目\",\"stage\":\"设计\",\"roadmap\":\"先设计\"}\n</project-workspace-plan>"
	var output string
	if _, err = store.db.ExecContext(ctx, `CREATE TRIGGER reject_plan_answer BEFORE UPDATE OF state ON project_inbox_messages WHEN NEW.state='processed' BEGIN SELECT RAISE(ABORT, 'reject'); END`); err != nil {
		t.Fatal(err)
	}
	if err = commitProjectDialogAnswerWithPlan(ctx, store, msg, raw, c, &base, &output); err == nil {
		t.Fatal("expected rollback")
	}
	p, err := store.ProjectPlan(ctx, c)
	if err != nil || p.Version != 0 {
		t.Fatalf("plan after rollback: %+v %v", p, err)
	}
	if _, err = store.db.ExecContext(ctx, `DROP TRIGGER reject_plan_answer`); err != nil {
		t.Fatal(err)
	}
	if err = commitProjectDialogAnswerWithPlan(ctx, store, msg, raw, c, &base, &output); err != nil {
		t.Fatal(err)
	}
	p, err = store.ProjectPlan(ctx, c)
	if err != nil || p.Version != 1 || p.Goal != "建设项目" || output != "好的。" {
		t.Fatalf("plan=%+v output=%q err=%v", p, output, err)
	}
	rows, err := routerReplyLedgerForDB(store.db).Replies(ctx, f.root, projectDialogScopeKey(msg.ProjectID, msg.ContextKey))
	if err != nil || len(rows) != 1 || rows[0].Body != output {
		t.Fatalf("reply=%+v %v", rows, err)
	}
	stale := post("b")
	consume(stale)
	if err = commitProjectDialogAnswerWithPlan(ctx, store, stale, raw, c, &base, &output); err != nil {
		t.Fatal(err)
	}
	p, err = store.ProjectPlan(ctx, c)
	if err != nil || p.Version != 1 || output != "好的。" {
		t.Fatalf("stale=%+v output=%q err=%v", p, output, err)
	}
}

func TestProjectWorkspacePlanTailValidation(t *testing.T) {
	for _, v := range []string{"普通回复", "答复\n<project-workspace-plan>\n{\"goal\":\"x\",\"extra\":true}\n</project-workspace-plan>", "答复\n<project-workspace-plan>\n{\"goal\":\"\"}\n</project-workspace-plan>", "答复\n<project-workspace-plan>\n{\"goal\":\"x\"} {}\n</project-workspace-plan>"} {
		if _, _, ok := projectPlanTail(v); ok {
			t.Errorf("accepted %q", v)
		}
	}
	if _, _, ok := projectPlanTail("答复\n<project-workspace-plan>\n{\"goal\":\"" + strings.Repeat("x", 4097) + "\"}\n</project-workspace-plan>"); ok {
		t.Fatal("accepted oversized goal")
	}
}

func TestProjectWorkspacePilotRoots(t *testing.T) {
	s := &Service{}
	for _, root := range []string{"a", "b"} {
		if err := s.SetProjectDialogActionPilot(&ProjectDialogActionPilot{
			ActorID: "owner", RootID: root, ProjectID: root, RootInstance: root, TaskID: "same",
			BindingRevision: 1, CutoverGeneration: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := s.projectDialogActionPilot("a"), s.projectDialogActionPilot("b")
	if a == nil || b == nil || a.RootID != "a" || b.RootID != "b" {
		t.Fatal("registration crossed roots")
	}
	if err := s.SetProjectDialogActionPilot(a); err != nil {
		t.Fatal(err)
	}
	if s.dialogPilots.CompareAndDelete("a", a) || s.dialogPilots.CompareAndDelete("a", b) {
		t.Fatal("stale or foreign cancellation succeeded")
	}
	if !s.dialogPilots.CompareAndDelete("b", b) || s.projectDialogActionPilot("a") == nil {
		t.Fatal("revoke crossed roots")
	}
}
