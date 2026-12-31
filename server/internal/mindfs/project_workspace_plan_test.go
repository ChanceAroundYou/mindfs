package mindfs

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

func TestProjectWorkspacePlanMultipleEntriesAndLegacy(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "workspace_plan_multiple")
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	msg := f.post(t, lcDeltaUser("方向", "multi", "user:multi", "main"))
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err = store.ProjectPlan(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_workspace_plans(project_id,root_instance,revision,version,goal,stage,roadmap,use_router) VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, 1, "旧目标", "旧阶段", "旧路线", 1)
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.ProjectPlan(ctx, c)
	if err != nil || len(old.Goals) != 1 || old.Goals[0].Title != "旧目标" {
		t.Fatalf("legacy %+v %v", old, err)
	}
	visible, p, ok := projectPlanTail("好的\n<project-workspace-plan>\n{\"goals\":[{\"title\":\"目标一\",\"status\":\"进行中\"},{\"title\":\"目标二\"}],\"stages\":[{\"title\":\"设计\"},{\"title\":\"实施\"}],\"roadmap\":\"逐步推进\"}\n</project-workspace-plan>")
	if !ok || visible != "好的" {
		t.Fatal("multi plan rejected")
	}
	p.Version = old.Version
	if err = store.SaveProjectPlan(ctx, c, p); err != nil {
		t.Fatal(err)
	}
	got, err := store.ProjectPlan(ctx, c)
	if err != nil || len(got.Goals) != 2 || got.Goals[0].Status != "进行中" || len(got.Stages) != 2 || got.Goal != "目标一" || !strings.Contains(got.background(), "目标二") {
		t.Fatalf("multi %+v %v", got, err)
	}
	_, update, ok := projectPlanTail("继续\n<project-workspace-plan>\n{\"roadmap\":\"新路线\"}\n</project-workspace-plan>")
	if !ok {
		t.Fatal("roadmap update rejected")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := saveDialogPlanTx(ctx, tx, c, got, update); err != nil || !saved {
		t.Fatalf("update %v %v", saved, err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	updated, err := store.ProjectPlan(ctx, c)
	if err != nil || len(updated.Goals) != 2 || len(updated.Stages) != 2 || updated.Roadmap != "新路线" {
		t.Fatalf("update lost entries: %+v %v", updated, err)
	}
	if _, err = store.db.ExecContext(ctx, `CREATE TRIGGER fail_plan_items BEFORE INSERT ON project_workspace_plan_items BEGIN SELECT RAISE(FAIL, 'forced failure'); END`); err != nil {
		t.Fatal(err)
	}
	tx, err = store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = saveDialogPlanTx(ctx, tx, c, updated, update); err == nil {
		t.Fatal("expected items failure")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	after, err := store.ProjectPlan(ctx, c)
	if err != nil || after.Version != updated.Version || after.Roadmap != updated.Roadmap {
		t.Fatalf("failed update persisted: %+v %v", after, err)
	}
}
