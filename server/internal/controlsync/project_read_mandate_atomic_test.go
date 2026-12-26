package controlsync

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestProjectReadMandateAtomicStaleRevoke(t *testing.T) {
	idx, err := NewProjectOwnerIndexAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	idx.data.Mandates[projectMandateKey("p", "a", ProjectReadMandateRole, "", "")] = ProjectMandate{ProjectID: "p", ActorID: "a", Role: ProjectReadMandateRole, Generation: 2}
	_, err = idx.RevokeWorkMandateAtGeneration("p", "a", ProjectReadMandateRole, "", "", 1)
	if !errors.Is(err, ErrProjectReadMandateGenerationStale) {
		t.Fatalf("stale revoke: %v", err)
	}
	got, _, err := idx.WorkMandate("p", "a", ProjectReadMandateRole, "", "")
	if err != nil || got.Revoked || got.Generation != 2 {
		t.Fatalf("new generation changed: %+v, %v", got, err)
	}
}

func TestProjectReadMandateConcurrentGrantRevoke(t *testing.T) {
	dir := t.TempDir()
	projects := newTestProjectMap(t, dir)
	ref := mustRegisterProject(t, projects, RootObservation{NodeID: "node", RootID: "root", RootInstance: "instance", Name: "project"})
	idx, err := NewProjectOwnerIndexAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = idx.AssignOwner(projects, ref, "actor"); err != nil {
		t.Fatal(err)
	}
	for gen := int64(1); gen <= 100; gen++ {
		_, err = IssueProjectReadMandate(idx, projects, ref, "actor", 2*gen-1, 0, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var grantErr, revokeErr error
		go func() {
			defer wg.Done()
			<-start
			_, grantErr = IssueProjectReadMandate(idx, projects, ref, "actor", 2*gen, 0, time.Now().Add(time.Hour))
		}()
		go func() { defer wg.Done(); <-start; _, revokeErr = RevokeProjectReadMandate(idx, ref, "actor", 2*gen-1) }()
		close(start)
		wg.Wait()
		if grantErr != nil || (revokeErr != nil && !errors.Is(revokeErr, ErrProjectReadMandateGenerationStale)) {
			t.Fatalf("grant %v revoke %v", grantErr, revokeErr)
		}
		got, ok, err := idx.WorkMandate(ref.ProjectID, "actor", ProjectReadMandateRole, "", "")
		if err != nil || !ok || got.Revoked || got.Generation != 2*gen {
			t.Fatalf("new generation revoked: %+v %v", got, err)
		}
	}
}

func TestProjectReadMandateRevokeRequiresOriginalRef(t *testing.T) {
	dir := t.TempDir()
	m := newTestProjectMap(t, dir)
	ref := mustRegisterProject(t, m, RootObservation{NodeID: "node", RootID: "root", RootInstance: "instance", Name: "project"})
	idx, err := NewProjectOwnerIndexAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = idx.AssignOwner(m, ref, "actor"); err != nil {
		t.Fatal(err)
	}
	if _, err = IssueProjectReadMandate(idx, m, ref, "actor", 1, 0, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	stale := ref
	stale.RootInstance = "replaced"
	if _, err = RevokeProjectReadMandate(idx, stale, "actor", 1); !errors.Is(err, ErrProjectRefStale) {
		t.Fatalf("wrong binding revoke: %v", err)
	}
	if _, err = idx.AssignOwner(m, ref, "other"); err != nil {
		t.Fatal(err)
	}
	if _, err = RevokeProjectReadMandate(idx, ref, "actor", 1); !errors.Is(err, ErrProjectRefStale) {
		t.Fatalf("wrong owner revoke: %v", err)
	}
	got, ok, err := idx.WorkMandate(ref.ProjectID, "actor", ProjectReadMandateRole, "", "")
	if err != nil || !ok || got.Revoked {
		t.Fatalf("changed: %+v %v", got, err)
	}
}
