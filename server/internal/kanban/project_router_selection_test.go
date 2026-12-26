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
