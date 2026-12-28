package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProjectDialogStop(t *testing.T) {
	f := newLCDeltaFixture(t, "proj_stop")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first := f.post(t, lcDeltaUser("queued", "u1", "r1", "other"))
	c, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	target := func(want string) {
		t.Helper()
		if _, got, err := f.svc.WorkspaceHistory(ctx, c, 0); err != nil || got != want {
			t.Fatalf("target %q want %q: %v", got, want, err)
		}
	}
	stop := func(id string) {
		t.Helper()
		if err := f.svc.StopProjectDialog(ctx, c, id); err != nil {
			t.Fatal(err)
		}
	}
	target(first.ID)
	other := f.postRef(t, lcRef(f.root, "other", "ri-other"), lcDeltaUser("another project", "x", "rx", "main"))
	for _, id := range []string{"", "missing", other.ID} {
		if err := f.svc.StopProjectDialog(ctx, c, id); err == nil {
			t.Fatalf("accepted %q", id)
		}
	}
	stop(first.ID)
	stop(first.ID)
	target("")
	if _, err := f.svc.RunProjectDialogTurn(ctx, first, 0); err == nil {
		t.Fatal("stopped input ran")
	}
	pilot := lcDeltaUser("pilot prompt", "u2", "r2", "main")
	pilot.Source = "pilot"
	active := f.post(t, pilot)
	if _, ok := lcDeltaBackground(f.prompt(t, active).Backgrounds, first.ID); ok {
		t.Fatal("stopped input leaked into prompt")
	}
	agent := newLCContextAgent(true)
	f.agent.inner = agent
	done := make(chan error, 1)
	go func() { done <- f.rs.ServeProjectDialog(ctx, c) }()
	defer func() { cancel(); <-done }()
	agent.waitStart(t, c.ContextKey)
	next := f.post(t, lcDeltaUser("next", "u3", "r3", "main"))
	target(active.ID)
	turn := f.svc.workspaceTurn(c)
	turn.SetReplyActivity("generating")
	if f.svc.WorkspaceActivity(c, active.ID) != "generating" || f.svc.WorkspaceActivity(c, next.ID) != "" {
		t.Fatal("activity must belong to the active message")
	}
	otherContext := c
	otherContext.SessionKey = "other"
	if f.svc.WorkspaceActivity(otherContext, active.ID) != "" {
		t.Fatal("activity crossed sessions")
	}
	finish := turn.BeginReplyTool()
	finishOther := turn.BeginReplyTool()
	finish()
	if f.svc.WorkspaceActivity(c, active.ID) != "tool" {
		t.Fatal("parallel tool was lost")
	}
	finishOther()
	if f.svc.WorkspaceActivity(c, active.ID) != "" {
		t.Fatal("stale generating status after tool")
	}
	turn.SetReplyQuestion("ask", true)
	turn.SetReplyQuestion("old", false)
	if f.svc.WorkspaceActivity(c, active.ID) != "awaiting" {
		t.Fatal("late answer cleared the current question")
	}
	turn.SetReplyQuestion("ask", false)
	if f.svc.WorkspaceActivity(c, active.ID) != "" {
		t.Fatal("stale question")
	}
	stop(active.ID)
	agent.waitStart(t, c.ContextKey)
	stop(active.ID)
	if !stoppedDialogInput(ctx, f.rs.taskStore(), active) {
		t.Fatal("hidden pilot lost its stop receipt")
	}
	target(next.ID)
	turn.SetReplyActivity("thinking")
	if f.svc.WorkspaceActivity(c, active.ID) != "" || f.svc.WorkspaceActivity(c, next.ID) != "" {
		t.Fatal("stopped turn changed the new turn")
	}
	if err := commitProjectDialogAnswer(ctx, f.rs.taskStore(), active, "late"); !errors.Is(err, ErrProjectInboxRevoked) {
		t.Fatalf("late reply: %v", err)
	}
	agent.releaseChannel(c.ContextKey) <- struct{}{}
	for {
		rows, _, err := f.svc.WorkspaceHistory(ctx, c, 0)
		if err != nil || len(rows) != 2 {
			t.Fatalf("history %v %v", rows, err)
		}
		if rows[0].ID != first.ID || rows[0].State != "stopped" || rows[1].ID != next.ID {
			t.Fatal(rows)
		}
		if rows[1].Answer != "" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("next reply missing")
		case <-time.After(10 * time.Millisecond):
		}
	}
	stop(next.ID)
	target("")
	result, err := f.svc.ProjectDialogResult(ctx, c, next.ID)
	if err != nil || result.Body == "" {
		t.Fatal("completed answer overwritten", err)
	}
	var count int
	if err := f.rs.taskStore().db.QueryRowContext(ctx, "SELECT count(*) FROM router_pending_user_inputs WHERE scope_key=? AND state='pending'", projectDialogScopeKey(c.ProjectID, c.ContextKey)).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
