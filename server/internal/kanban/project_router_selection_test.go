package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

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
	if _, err = db.ExecContext(ctx, "ALTER TABLE project_router_selection DROP COLUMN fast_service"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = ensureProjectContextSchema(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	cfg := f.svc.ProjectRouterConfig(c.Ref)
	if cfg.Agent != "codex" || cfg.Model != "astra" || cfg.Normalized().Effort != defaultRouterEffort || cfg.FastService != "" {
		t.Fatalf("lost old selection: %v", cfg)
	}
}

func TestProjectDefaultModelEffortEventContinuation(t *testing.T) {
	ctx := t.Context()
	f := newLCTaskEventFixture(t, "default_effort_event")
	binding := f.ensureBinding(t, f.ref)
	requests := make(chan RouterAgentRequest, 2)
	release := make(chan struct{})
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(_ context.Context, req RouterAgentRequest) {
			requests <- req
			if a.calls.Load() == 1 {
				<-release
			}
		}
	})
	user := f.postUser(t, "first", "start")
	cancel, done := lcStartServe(t, f.svc, f.rs, binding)
	defer lcStopServe(t, cancel, done)
	first := <-requests
	if first.Agent != "claude" || first.Model != "" || first.Effort != "low" {
		t.Fatalf("first request: %+v", first)
	}
	if err := f.svc.SelectProjectRouterEffort(ctx, binding, "claude", "", "high"); err != nil {
		t.Fatal(err)
	}
	reloaded := NewService(f.svc.Roots)
	reloaded.SetRouterConfig(f.svc.RouterConfig())
	store, err := reloaded.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := reloaded.ProjectRouterConfig(binding.Ref); got.Agent != "claude" || got.Model != "" || got.Effort != "high" {
		t.Fatalf("reloaded selection: %+v", got)
	}
	if err := f.svc.SelectProjectRouter(ctx, binding, "codex", ""); err != ErrProjectContextTurnActive {
		t.Fatalf("active switch: %v", err)
	}
	batch := lcTaskEventBatch(f.root, "event-next", TaskWakeEvent{TaskID: "task-a", RunID: "run-a", Reason: "success", Number: 7})
	_, created, err := f.postEvent(t, ctx, binding, batch)
	if err != nil || !created {
		t.Fatalf("event: %v %v", created, err)
	}
	_, created, err = f.postEvent(t, ctx, binding, batch)
	if err != nil || created {
		t.Fatalf("duplicate: %v %v", created, err)
	}
	close(release)
	var next RouterAgentRequest
	select {
	case next = <-requests:
	case <-time.After(4 * time.Second):
		t.Fatal("event not dispatched")
	}
	eventKey := (&ProjectContextTurn{ProjectID: binding.ProjectID, ContextKey: binding.ContextKey, Ref: binding.Ref, background: true}).RuntimeSessionKey()
	if next.Agent != "claude" || next.Model != "" || next.Effort != "high" || first.SessionKey != binding.SessionKey || next.SessionKey != eventKey || next.SessionKey == first.SessionKey {
		t.Fatalf("next request: %+v", next)
	}
	if !strings.Contains(next.Prompt, "task-a") || !strings.Contains(next.Prompt, "run-a") {
		t.Fatal("event task/run missing from continuation request")
	}
	waitForCondition(t, func() bool { return f.receipt(t, batch.RequestID).State == ProjectInboxProcessed })
	if f.receipt(t, projectDialogInboxRequestID(user.ID)).State != ProjectInboxProcessed || f.agent.calls.Load() != 2 {
		t.Fatal("unexpected dispatch count or receipt")
	}
	t.Logf("simulated requests: first=%s/%q/%s next=%s/%q/%s same_session=%t; event=task-a/run-a/success processed; calls=%d", first.Agent, first.Model, first.Effort, next.Agent, next.Model, next.Effort, first.SessionKey == next.SessionKey, f.agent.calls.Load())
}

func TestProjectFastServiceNextTurn(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "fast_next")
	msg := f.post(t, lcDeltaUser("开始", "a", "user:a", "main"))
	c, ok, err := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := f.svc.SelectProjectRouterEffort(ctx, c, "codex", "astra", "persistent"); err != nil {
		t.Fatal(err)
	}
	initial := f.svc.ProjectRouterConfig(c.Ref)
	gate := f.rs.projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
	gate <- struct{}{}
	on, off := "on", "off"
	err = f.svc.SelectProjectRouterSettings(ctx, c, "codex", "astra", nil, &on)
	gate.release()
	if err != nil || initial.FastService != "" {
		t.Fatal("failed to change future turns independently", err)
	}
	reloaded := NewService(f.svc.Roots)
	store, err := reloaded.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := reloaded.ProjectRouterConfig(c.Ref); got.FastService != "on" || got.Effort != "persistent" {
		t.Fatalf("lost selection: %+v", got)
	}
	other := c.Ref
	other.Revision++
	if reloaded.ProjectRouterConfig(other).FastService != "" || reloaded.ProjectRouterConfig(c.Ref).WithAgentOverride("claude").FastService != "" {
		t.Fatal("leaked FAST")
	}
	if err := f.svc.SelectProjectRouterEffort(ctx, c, "codex", "astra", "high"); err != nil || f.svc.ProjectRouterConfig(c.Ref).FastService != "on" {
		t.Fatal("effort changed FAST", err)
	}
	if err := f.svc.SelectProjectRouterSettings(ctx, c, "codex", "astra", nil, &off); err != nil || f.svc.ProjectRouterConfig(c.Ref).FastService != "off" {
		t.Fatal("explicit off not saved", err)
	}
	if err := f.svc.SelectProjectRouter(ctx, c, "claude", "other"); err != nil || f.svc.ProjectRouterConfig(c.Ref).FastService != "" {
		t.Fatal("retained FAST on agent change", err)
	}
}
