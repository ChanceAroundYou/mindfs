package kanban

import (
	"errors"
	"testing"
)

func TestLCProjectCutoverRoute(t *testing.T) {
	e := lcCutoverNewEnv(t)
	e.createTask(lcCutoverTaskID, StatusPending)
	read := func() (ProjectCutoverState, error) { return e.co().ResolveTask(e.ctx, e.root.ID, lcCutoverTaskID) }
	got, err := read()
	if err != nil || got.Owner != ProjectCutoverSideLegacy || got.Binding != (ProjectContext{}) || got.Recorded {
		t.Fatalf("legacy %+v %v", got, err)
	}
	if _, err = e.co().ResolveTask(e.ctx, "unrelated", lcCutoverTaskID); err == nil {
		t.Fatal("foreign root")
	}
	lcCutoverSeedBinding(t, e.store, e.binding)
	got, err = read()
	if err != nil || got.Binding != e.binding || got.Recorded || got.Owner != ProjectCutoverSideLegacy {
		t.Fatalf("shadow %+v %v", got, err)
	}
	frozen, err := e.co().Freeze(e.ctx, e.req(e.binding, 0))
	must(t, err, "freeze")
	got, err = read()
	if err != nil || got.Phase != ProjectCutoverPhaseFrozen || got.Generation != frozen.Generation {
		t.Fatalf("freeze %+v %v", got, err)
	}
	_, err = e.co().SwitchToProject(e.ctx, e.req(e.binding, frozen.Generation))
	must(t, err, "switch")
	if _, err = e.co().ResolveMain(e.ctx, e.binding); err == nil {
		t.Fatal("missing main")
	}
	main := lcCutoverBindingVariant(e.root.ID, "", ProjectMainContextKey, lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 1)
	lcCutoverSeedBinding(t, e.store, main)
	e.reopen()
	got, err = read()
	if err != nil || got.Owner != ProjectCutoverSideProject || got.Binding != e.binding {
		t.Fatalf("project %+v %v", got, err)
	}
	target, err := e.co().ResolveMain(e.ctx, got.Binding)
	if err != nil || target != main {
		t.Fatalf("wrong main %+v %v", target, err)
	}
	newer := main
	newer.Revision++
	newer.Ref.Revision++
	lcCutoverSeedBinding(t, e.store, newer)
	if _, err = read(); !errors.Is(err, ErrProjectCutoverTargetMismatch) {
		t.Fatalf("stale owner: %v", err)
	}
	if _, err = e.co().ResolveMain(e.ctx, e.binding); err == nil {
		t.Fatal("mixed revision")
	}
	_, err = e.store.db.Exec("DELETE FROM project_contexts WHERE task_id=?", lcCutoverTaskID)
	must(t, err, "lose binding")
	if _, err = read(); err == nil {
		t.Fatal("lost task binding fell back to legacy")
	}
}
