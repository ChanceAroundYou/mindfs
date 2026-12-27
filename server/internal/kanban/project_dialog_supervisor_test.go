package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProjectDialogSupervisorLegacyOffRequiresSelectionAndGrant(t *testing.T) {
	f := newLCConsumeFixture(t, "proj_supervisor_off", false)
	ctx := context.Background()
	t.Cleanup(f.rs.Close)
	c, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
		RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := f.svc.Roots.GetRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	grant := &ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID,
		RootInstance: f.ref.RootInstance, RootPath: root.RootPath,
		Capability: lcVerifiedReadCap(), ExpiresAt: time.Now().Add(time.Hour)}
	f.svc.SetProjectDialogReadGrant(grant)
	sup := &projectDialogSupervisor{svc: f.svc, ctx: ctx}
	if err := sup.authorize(c); !errors.Is(err, ErrRouterReadDisabled) {
		t.Fatalf("missing selection: %v", err)
	}
	_, err = f.store(t).db.ExecContext(ctx, `INSERT INTO project_router_selection
 (node_id,root_id,project_id,root_instance,revision,agent,model,effort) VALUES (?,?,?,?,?,?,?,?)`,
		c.NodeID, c.RootID, c.ProjectID, c.RootInstance, c.Revision, "codex", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.authorize(c); err != nil {
		t.Fatalf("selected and granted: %v", err)
	}
	f.svc.SetProjectDialogReadGrant(nil)
	if err := sup.authorize(c); !errors.Is(err, ErrRouterReadUnauthorized) {
		t.Fatalf("revoked grant: %v", err)
	}
	f.svc.SetProjectDialogReadGrant(grant)
	if _, err := f.store(t).db.ExecContext(ctx, `UPDATE project_router_selection SET agent='disabled' WHERE project_id=?`, c.ProjectID); err != nil {
		t.Fatal(err)
	}
	if err := sup.authorize(c); !errors.Is(err, ErrRouterReadDisabled) {
		t.Fatalf("disabled selection: %v", err)
	}
}

func lcSupervisorRouteConfig() RouterConfig {
	return RouterConfig{
		Mode: RouterModeRoute, Agent: "claude", Effort: "low",
		TurnTimeout: 5 * time.Second, IdleClose: time.Hour,
	}.Normalized()
}

func TestLCProjectDialogSupervisorStartupAuthority(t *testing.T) {
	t.Run("authoritative_main_context_dispatched", func(t *testing.T) {
		f := newLCConsumeFixture(t, "proj_supervisor_main", false)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		t.Cleanup(f.rs.Close)
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		msg := f.post(t, lcDeltaUser("启动恢复主上下文", "a", "ra", "main"))
		rootInfo, err := f.svc.Roots.GetRoot(f.root)
		if err != nil {
			t.Fatal(err)
		}
		f.svc.SetRouterConfig(lcSupervisorRouteConfig())
		f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance,
			RootPath: rootInfo.RootPath, Capability: lcVerifiedReadCap(),
			ExpiresAt: time.Now().Add(time.Hour),
		})
		f.svc.StartProjectDialogSupervisor(ctx)
		t.Cleanup(f.svc.StopProjectDialogSupervisor)
		waitForCondition(t, func() bool {
			return f.getReceipt(t, ctx, msg.ID).State == ProjectInboxProcessed
		})
		if got := f.agent.calls.Load(); got != 1 {
			t.Fatalf("agent calls=%d, want 1", got)
		}
		status := f.svc.ProjectDialogSupervisorStatus()
		if len(status) != 1 || !status[0].Active || status[0].Revision != f.ref.Revision {
			t.Fatalf("supervisor status=%+v", status)
		}
	})

	t.Run("owner_mismatch_not_authoritative", func(t *testing.T) {
		f := newLCConsumeFixture(t, "proj_supervisor_tampered", false)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		t.Cleanup(f.rs.Close)
		if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		msg := f.post(t, lcDeltaUser("所有者不一致不得恢复", "b", "rb", "main"))
		if _, err := f.store(t).db.ExecContext(ctx,
			`UPDATE project_owners SET revision = revision + 1 WHERE project_id = ?`, f.ref.ProjectID); err != nil {
			t.Fatal(err)
		}
		rootInfo, err := f.svc.Roots.GetRoot(f.root)
		if err != nil {
			t.Fatal(err)
		}
		f.svc.SetRouterConfig(lcSupervisorRouteConfig())
		f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance,
			RootPath: rootInfo.RootPath, Capability: lcVerifiedReadCap(),
			ExpiresAt: time.Now().Add(time.Hour),
		})
		f.svc.StartProjectDialogSupervisor(ctx)
		t.Cleanup(f.svc.StopProjectDialogSupervisor)
		time.Sleep(120 * time.Millisecond)
		if got := f.agent.calls.Load(); got != 0 {
			t.Fatalf("tampered owner dispatched calls=%d, want 0", got)
		}
		if status := f.svc.ProjectDialogSupervisorStatus(); len(status) != 0 {
			t.Fatalf("tampered owner status=%+v, want none", status)
		}
		if got := f.getReceipt(t, ctx, msg.ID).State; got != ProjectInboxReceived {
			t.Fatalf("tampered owner receipt=%s, want received", got)
		}
	})
}
