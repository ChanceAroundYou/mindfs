package kanban

import (
	"errors"
	"testing"
	"time"
)

func TestProjectMultiRegistration(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	first := lcCutoverTaskID
	const second = "task_secondary"
	f.createTask(second)
	f.bindTask(second, 1)
	for _, id := range []string{first, second} {
		gen := lcControlToProject(t, f, id)
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, id, gen, "operator", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	fresh := NewService(testRoots{root: f.e.root})
	fresh.stores = map[string]*TaskStore{f.root: f.e.store}
	for _, id := range []string{first, second} {
		p, err := fresh.ProjectPilotPreflight(f.ctx, f.root, id)
		if err != nil || !p.Pilot.Eligible || p.Pilot.TaskID != id {
			t.Fatalf("fresh: %+v %v", p, err)
		}
	}
	if _, err := fresh.ProjectPilotRevoke(f.ctx, f.root, first, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, second, 2, "operator", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatal(err)
	}
	a, _ := f.svc.ProjectPilotPreflight(f.ctx, f.root, first)
	b, _ := f.svc.ProjectPilotPreflight(f.ctx, f.root, second)
	if a.Pilot.Eligible || !b.Pilot.Eligible {
		t.Fatalf("revocation leaked: %+v %+v", a, b)
	}
}
