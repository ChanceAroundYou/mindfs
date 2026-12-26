package kanban

import "testing"

func TestProjectRouterSelection(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "workspace_agent")
	msg := f.post(t, lcDeltaUser("方向", "a", "user:a", "main"))
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	base := f.svc.RouterConfig()
	run, err := f.svc.RunProjectDialogTurn(ctx, msg, 0)
	if err != nil {
		t.Fatal(err)
	}
	rs := f.svc.RouterServiceForRoot(f.root)
	gate := rs.projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
	gate <- struct{}{}
	if err := f.svc.SelectProjectRouter(ctx, c, "codex", "test-model"); err == nil {
		t.Fatal("changed active turn")
	}
	gate.release()
	if err := f.svc.SelectProjectRouter(ctx, c, "codex", "test-model"); err != nil {
		t.Fatal(err)
	}
	other := c.Ref
	other.Revision++
	if got := f.svc.ProjectRouterConfig(other); got.Agent != base.Agent || got.Model != base.Model {
		t.Fatal("selection leaked to another revision")
	}
	next := f.post(t, lcDeltaUser("继续", "b", "user:b", "main"))
	out, err := f.svc.RunProjectDialogTurn(ctx, next, 0)
	if err != nil {
		t.Fatal(err)
	}
	if out.Session.Agent != "codex" || out.Session.Model != "test-model" || run.Session.SessionKey != out.Session.SessionKey {
		t.Fatal(out.Session)
	}
	if f.svc.RouterConfig().Agent != base.Agent || f.svc.RouterConfig().Model != base.Model {
		t.Fatal("changed defaults")
	}
}

func TestProjectEffortNextTurn(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "effort_next")
	msg := f.post(t, lcDeltaUser("开始", "a", "user:a", "main"))
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	base := f.svc.RouterConfig()
	if err = f.svc.SelectProjectRouter(ctx, c, "codex", "astra"); err != nil {
		t.Fatal(err)
	}
	first, err := f.svc.RunProjectDialogTurn(ctx, msg, 0)
	if err != nil {
		t.Fatal(err)
	}
	gate := f.svc.RouterServiceForRoot(f.root).projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
	gate <- struct{}{}
	err = f.svc.SelectProjectRouterEffort(ctx, c, "codex", "astra", "high")
	gate.release()
	if err != nil {
		t.Fatal(err)
	}
	if first.Session.Effort == "high" {
		t.Fatal("running snapshot mutated")
	}
	out, err := f.svc.RunProjectDialogTurn(ctx, f.post(t, lcDeltaUser("继续", "b", "user:b", "main")), 0)
	if err != nil || out.Session.Effort != "high" || out.Session.SessionKey != first.Session.SessionKey {
		t.Fatalf("%+v %v", out.Session, err)
	}
	other := c.Ref
	other.Revision++
	if f.svc.ProjectRouterConfig(other).Effort != base.Effort || f.svc.RouterConfig().Effort != base.Effort {
		t.Fatal("project override leaked")
	}
	if err = f.svc.SelectProjectRouterEffort(ctx, c, "codex", "astra", ""); err != nil || f.svc.ProjectRouterConfig(c.Ref).Normalized().Effort == "high" {
		t.Fatal("reset failed", err)
	}
	if err = f.svc.SelectProjectRouterEffort(ctx, c, "codex", "astra", "high"); err != nil {
		t.Fatal(err)
	}
	if err = f.svc.SelectProjectRouter(ctx, c, "claude", "other"); err != nil || f.svc.ProjectRouterConfig(c.Ref).Effort == "high" {
		t.Fatal("retained incompatible effort", err)
	}
}

func TestProjectEffortUpgrade(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "effort_upgrade")
	msg := f.post(t, lcDeltaUser("开始", "a", "user:a", "main"))
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err = f.svc.SelectProjectRouter(ctx, c, "codex", "astra"); err != nil {
		t.Fatal(err)
	}
	db := f.rs.taskStore().db
	if _, err = db.ExecContext(ctx, "ALTER TABLE project_router_selection DROP COLUMN effort"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = ensureProjectContextSchema(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	cfg := f.svc.ProjectRouterConfig(c.Ref)
	if cfg.Agent != "codex" || cfg.Model != "astra" || cfg.Normalized().Effort != defaultRouterEffort {
		t.Fatalf("lost old selection: %v", cfg)
	}
}
