package app

import (
	"context"
	"path/filepath"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

func TestWorkerResourceResolverRechecksBothProjectsAndAccount(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	a := f.handler.AppContext
	accounts, err := auth.EnsureStoreAt(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	user, err := accounts.Create("worker", "test-account-secret", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	a.Auth = accounts
	a.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, user.ID)
	f.svc.SetApprovalUserProvider(a.RuntimeUserID)
	ref, ok, err := f.projects.Resolve("home", f.rootA.ID)
	if !ok || err != nil {
		t.Fatal(err)
	}
	if _, err = f.owners.AssignOwner(f.projects, ref, "owner-2"); err != nil {
		t.Fatal(err)
	}
	store, err := f.svc.TaskStoreForRoot(f.rootA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mindfs.NewProjectOwnership(store, "home", f.link).PutProjectOwner(f.ctx, ref, "owner-2", 0); err != nil {
		t.Fatal(err)
	}
	inactive, changed := "", ""
	a.ProjectPilotControl = &api.PilotControl{Observe: func(_ context.Context, id string) (api.ProjectWorkspace, error) {
		b, owner := f.refB, "owner-1"
		if id == ref.RootID {
			b, owner = ref, "owner-2"
		}
		if id == changed {
			b.Revision++
		}
		return api.ProjectWorkspace{Enabled: true, Ready: true, Active: id != inactive, Main: mindfs.ProjectContext{Ref: b, OwnerID: owner}}, nil
	}}
	lookup := newLifecycleAuthorityResolver(f.projects, f.owners, f.svc, f.link).workerResourceResolver(f.handler)
	check := func(allowed bool) {
		t.Helper()
		got, e := lookup(f.ctx, f.refB, ref.ProjectID)
		if allowed != (e == nil) || allowed && got != ref {
			t.Fatalf("allowed=%v ref=%+v err=%v", allowed, got, e)
		}
	}
	check(true)
	for _, id := range []string{ref.RootID, f.refB.RootID} {
		inactive = id
		check(false)
		inactive = ""
		changed = id
		check(false)
		changed = ""
	}
	f.svc.SetApprovalUserProvider(func() string { return "other" })
	check(false)
	f.svc.SetApprovalUserProvider(a.RuntimeUserID)
	for _, disable := range []bool{true, false} {
		if _, err := accounts.Update(user.ID, auth.UpdateInput{Disabled: &disable}); err != nil {
			t.Fatal(err)
		}
		check(!disable)
	}
	role := string(actionclass.RoleRouter)
	if _, err := f.owners.GrantWorkMandate(f.projects, ref, controlsync.ProjectMandate{ActorID: "owner-2", Role: role, Generation: 1, Scopes: []string{"project"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owners.RevokeWorkMandate(ref.ProjectID, "owner-2", role, "", ""); err != nil {
		t.Fatal(err)
	}
	check(false)
}
