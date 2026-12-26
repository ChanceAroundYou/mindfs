package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/auth"
	"mindfs/server/internal/kanban"
)

func TestLCProjectReadMandateDifferentWorkspaceAccount(t *testing.T) {
	f := newLCGrantFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr, primary := prmBuildWorkspace(t, ctx, f.shared)
	_, ref := lcGrantSetupProject(t, f, ctx, primary, "account-isolation")
	user, err := f.shared.auth.Create("other-account", "test-password", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	mgr.SetBaseDir(filepath.Join(t.TempDir(), "users"))
	other, err := mgr.Workspace(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.ApplyProjectReadMandate(ctx, other, ProjectReadMandateInput{
		Action: ProjectReadMandateIssue, Ref: ref, ActorID: kanban.ProjectMainContextKey,
		ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
	})
	if err == nil {
		t.Fatal("different account issued mandate without its own main context")
	}
	_, ok, err := f.owners.WorkMandate(ref.ProjectID, kanban.ProjectMainContextKey, "router", "", "")
	if err != nil || ok {
		t.Fatalf("unexpected mandate: found=%v err=%v", ok, err)
	}
	prmIssue(t, mgr, primary, ctx, ref, 1, time.Hour)
}
