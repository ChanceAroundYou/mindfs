package mindfs

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

func TestProjectTaskEditAppliesPartialPlanAndBlocksDependencies(t *testing.T) {
	ctx := context.Background()
	store, err := NewTaskStore(fs.NewRootInfo("root-edit", "root-edit", t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	create := func(id, name string) Task {
		t.Helper()
		task, err := store.CreateTask(ctx, Task{ID: id, RootID: "root-edit", Name: name, Status: StatusPending}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created"})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	dep := create("dep", "Dependency")
	task := create("task", "Original title")
	goal, title := "ship useful result", "Revised title"
	acceptance := []string{"has output"}
	depends := []string{dep.ID}
	edit := projectTaskEdit{Title: &title, Goal: &goal, Acceptance: &acceptance, DependsOn: &depends}
	stamp, err := projectTaskEditStamp(ctx, store, task, nil, edit)
	if err != nil {
		t.Fatal(err)
	}
	info, err := applyProjectTaskEdit(ctx, store, task, nil, edit, stamp)
	if err != nil {
		t.Fatal(err)
	}
	if info["goal"] != goal || info["blocked"] != true || info["revision"] != int64(1) {
		t.Fatalf("info = %#v", info)
	}
	updated, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != title {
		t.Fatalf("title = %q, want %q", updated.Name, title)
	}
	if _, err := applyProjectTaskEdit(ctx, store, task, nil, edit, "stale"); err == nil {
		t.Fatal("expected stale stamp rejection")
	}
}

func TestProjectTaskEditRejectsDependencyCyclesAndStartedTasks(t *testing.T) {
	ctx := context.Background()
	store, err := NewTaskStore(fs.NewRootInfo("root-edit", "root-edit", t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	create := func(id string) Task {
		t.Helper()
		task, err := store.CreateTask(ctx, Task{ID: id, RootID: "root-edit", Name: id, Status: StatusPending}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created"})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	a, b := create("a"), create("b")
	deps := []string{a.ID}
	editB := projectTaskEdit{DependsOn: &deps}
	stamp, err := projectTaskEditStamp(ctx, store, b, nil, editB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, store, b, nil, editB, stamp); err != nil {
		t.Fatal(err)
	}
	back := []string{b.ID}
	editA := projectTaskEdit{DependsOn: &back}
	stamp, err = projectTaskEditStamp(ctx, store, a, nil, editA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, store, a, nil, editA, stamp); err == nil {
		t.Fatal("expected cycle rejection")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET started_at='started' WHERE id=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	title := "changed"
	editA = projectTaskEdit{Title: &title}
	stamp, err = projectTaskEditStamp(ctx, store, a, nil, editA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectTaskEdit(ctx, store, a, nil, editA, stamp); err == nil {
		t.Fatal("expected started task rejection")
	}
}
