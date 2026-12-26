package kanban

import (
	"errors"
	"testing"
	"time"
)

func TestProjectPilotClaimRenewalAfterRestart(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	lcControlToProject(t, f, task)
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.co().ClaimExecution(f.ctx, ProjectCutoverClaimRequest{RootID: f.root, TaskID: task, Binding: f.binds[task], ExpectedGeneration: 2, Side: ProjectCutoverSideProject, EffectID: "unsettled"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.store.db.ExecContext(f.ctx, `UPDATE project_pilot_registration SET expires_ns=? WHERE root_id=? AND task_id=?`, time.Now().Add(-time.Minute).UnixNano(), f.root, task); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	pre, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, task)
	if err != nil || pre.UnresolvedClaims != 1 || !pre.PilotExpired || !pre.PilotRenewable {
		t.Fatalf("expired claim preflight: %+v %v", pre, err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "other", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("wrong actor renewal: %v", err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 3, "operator-control", time.Hour); !errors.Is(err, ErrProjectCutoverGenerationConflict) {
		t.Fatalf("wrong generation renewal: %v", err)
	}
	pre, err = f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour)
	if err != nil || !pre.Pilot.Eligible || pre.UnresolvedClaims != 1 {
		t.Fatalf("renew: %+v %v", pre, err)
	}
	if _, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, task, 3); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("claim barrier weakened: %v", err)
	}
}

func TestProjectPilotClaimCannotRegisterOrRevive(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	lcControlToProject(t, f, task)
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	if _, err := f.e.co().ClaimExecution(f.ctx, ProjectCutoverClaimRequest{RootID: f.root, TaskID: task, Binding: f.binds[task], ExpectedGeneration: 2, Side: ProjectCutoverSideProject, EffectID: "unsettled"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("new registration with claim: %v", err)
	}

	b := f.binds[task]
	candidate := &ProjectDialogActionPilot{ActorID: "operator-control", RootID: f.root, TaskID: task, ProjectID: b.ProjectID, RootInstance: b.Ref.RootInstance, BindingRevision: b.Ref.Revision, CutoverGeneration: 2, ExpiresAt: time.Now().Add(time.Hour)}
	if err := registerPilot(f.ctx, f.e.store, candidate); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("atomic new registration with claim: %v", err)
	}
}

func TestProjectPilotClaimCannotReviveRevokedRegistration(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	lcControlToProject(t, f, task)
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.co().ClaimExecution(f.ctx, ProjectCutoverClaimRequest{RootID: f.root, TaskID: task, Binding: f.binds[task], ExpectedGeneration: 2, Side: ProjectCutoverSideProject, EffectID: "unsettled"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("revoked registration with claim: %v", err)
	}
}
