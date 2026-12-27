package kanban

import (
	"context"
	"testing"
	"time"
)

type wakeLegacyOwnerSource struct {
	*legacyOwnerSource
	cap RouterReadCapability
}

func (s *wakeLegacyOwnerSource) ResolveProjectDialogReadGrant(_ context.Context, r ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error) {
	return &ProjectDialogReadGrant{ActorID: "operator", ProjectID: r.ProjectID, RootID: r.RootID, RootInstance: r.Ref.RootInstance, Revision: r.Ref.Revision, RootPath: r.RootPath, Capability: s.cap}, nil
}

// A durable owner must survive reopening the store. Expiry of a legacy
// lease is not simulated by sleeping: only the wake scheduler's clock moves.
func TestProjectOwnerWakeAfterReopen(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	type card struct {
		id                   string
		generation, revision int64
	}
	create := func(name string) card {
		t.Helper()
		detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: name, Input: "work"})
		if err != nil {
			t.Fatal(err)
		}
		id := detail.Task.ID
		f.bindTask(id, 1)
		gen := lcControlToProject(t, f, id)
		pre, err := f.svc.BindProjectTask(f.ctx, f.root, id, gen, "operator")
		if err != nil || !pre.Pilot.Eligible || !pre.PilotExpiresAt.IsZero() || pre.PilotRevision >= 0 {
			t.Fatalf("bind %s: %+v %v", id, pre, err)
		}
		return card{id, gen, pre.PilotRevision}
	}
	a, b := create("first"), create("second")
	// A pre-upgrade timed registration has actually expired on the wall clock.
	// The owner authority is separate from the expired legacy approval.
	source := &wakeLegacyOwnerSource{legacyOwnerSource: &legacyOwnerSource{allowed: true}, cap: lcVerifiedReadCap()}
	f.svc.SetApprovalUserProvider(func() string { return "operator" })
	f.svc.SetProjectDialogReadGrantSource(source)
	expired := time.Now().Add(-time.Hour).UnixNano()
	if _, err := f.e.store.db.ExecContext(f.ctx, `UPDATE project_pilot_registration SET owner_revision=0, expires_ns=? WHERE root_id=? AND task_id=?`, expired, f.root, b.id); err != nil {
		t.Fatal(err)
	}
	b.revision = -expired
	recoverWakes := func() {
		t.Helper()
		if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
			t.Fatal(err)
		}
	}
	recoverWakes()
	for _, c := range []card{a, b} {
		if rows := lcWakeProjectRows(t, f, c.id); len(rows) != 1 {
			t.Fatalf("missing subscription %s: %+v", c.id, rows)
		}
	}
	if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, a.id, a.generation); err != nil {
		t.Fatal(err)
	}
	f.advance(26 * time.Hour)
	f.restart()
	recoverWakes()
	cold := NewService(testRoots{root: f.e.root})
	cold.stores = map[string]*TaskStore{f.root: f.e.store}
	cold.SetApprovalUserProvider(func() string { return "operator" })
	cold.SetProjectDialogReadGrantSource(source)
	if cold.taskPilot(f.root, a.id) != nil {
		t.Fatal("revoked registration revived")
	}
	pre, err := cold.ProjectPilotPreflight(f.ctx, f.root, b.id)
	if err != nil || !pre.Pilot.Eligible || !pre.PilotExpiresAt.IsZero() || pre.PilotRevision != b.revision || pre.Generation != b.generation {
		t.Fatalf("lost sibling: %+v %v", pre, err)
	}
	// Losing owner authority must immediately restore expiry enforcement.
	source.allowed = false
	denied, err := cold.ProjectPilotPreflight(f.ctx, f.root, b.id)
	if err != nil || denied.Pilot.Eligible || !denied.PilotExpired {
		t.Fatalf("revoked owner accepted: %+v %v", denied, err)
	}
	source.allowed = true
	f.setTaskError(a.id, "revoked event")
	f.setTaskError(b.id, "active event")
	f.sweepOK()
	req := f.requestFor(b.id)
	if req == "" || len(f.messages()) != 1 || f.requestFor(a.id) != "" || len(f.extern) != 0 {
		t.Fatalf("deliveries: revoked=%q active=%q messages=%d external=%d", f.requestFor(a.id), req, len(f.messages()), len(f.extern))
	}
	f.restart()
	recoverWakes()
	f.sweepOK()
	f.process(req)
	f.advance(time.Minute)
	f.sweepOK()
	f.restart()
	recoverWakes()
	f.advance(time.Minute)
	f.sweepOK()
	if claim, ok := f.claimFor(b.id, req); !ok || claim.state != ProjectCutoverClaimResolved {
		t.Fatalf("unsettled: %+v", claim)
	}
	if len(f.messages()) != 1 || f.agent.calls.Load() != 1 || len(f.extern) != 0 || len(f.claims(a.id)) != 0 || len(f.claims(b.id)) != 1 {
		t.Fatalf("after reopens: calls=%d messages=%d external=%d revoked=%+v active=%+v", f.agent.calls.Load(), len(f.messages()), len(f.extern), f.claims(a.id), f.claims(b.id))
	}
}
