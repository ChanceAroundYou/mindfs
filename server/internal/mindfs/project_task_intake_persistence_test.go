package mindfs

import (
	"context"
	"errors"
	"testing"
)

func TestProjectTaskIntakePersistentIdentity(t *testing.T) {
	ctx := context.Background()
	f := newLCDialogActionFixture(t, "intake_identity", nil)
	ctx = context.WithValue(ctx, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: "message-1", Sequence: 1, Goal: "one goal"})
	input := CreateTaskInput{RootID: f.rootID, Name: "first task", Input: "original body"}
	a, replay, complete, err := f.svc.CreateProjectTaskOnce(ctx, input)
	if err != nil || replay || complete {
		t.Fatalf("first %+v %v %v %v", a, replay, complete, err)
	}
	b, replay, complete, err := f.svc.CreateProjectTaskOnce(ctx, input)
	if err != nil || !replay || complete || b.Task.ID != a.Task.ID {
		t.Fatalf("pending replay %+v %v %v %v", b, replay, complete, err)
	}
	changed := input
	changed.Name = "different"
	if _, _, _, err = f.svc.CreateProjectTaskOnce(ctx, changed); !errors.Is(err, ErrProjectTaskIntakeConflict) {
		t.Fatal("changed name reused key")
	}
	changed = input
	changed.Input = "different"
	if _, _, _, err = f.svc.CreateProjectTaskOnce(ctx, changed); !errors.Is(err, ErrProjectTaskIntakeConflict) {
		t.Fatal("changed body reused key")
	}
	tree := WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: "message-1", Sequence: 1, Goal: "one goal", CreateWorktree: true})
	if _, _, _, err = f.svc.CreateProjectTaskOnce(tree, input); !errors.Is(err, ErrProjectTaskIntakeConflict) {
		t.Fatalf("changed worktree reused key: %v", err)
	}
	changedGoal := context.WithValue(ctx, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: "message-1", Sequence: 1, Goal: "different"})
	if _, _, _, err = f.svc.CreateProjectTaskOnce(changedGoal, input); err == nil {
		t.Fatal("changed goal reused key")
	}
	if err = f.svc.CompleteProjectTaskIntake(ctx, f.rootID, a.Task.ID); err != nil {
		t.Fatal(err)
	}
	_, replay, complete, err = f.svc.CreateProjectTaskOnce(ctx, input)
	if err != nil || !replay || !complete {
		t.Fatalf("completed replay %v %v %v", replay, complete, err)
	}
	reopened := NewService(f.svc.Roots)
	reopenedStore, err := reopened.taskStore(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedStore.Close()
	if reopenedStore == f.store || reopenedStore.db == f.store.db {
		t.Fatal("expected independent service and database handle")
	}
	recovered, replay, complete, err := reopened.CreateProjectTaskOnce(ctx, input)
	if err != nil || !replay || !complete || recovered.Task.ID != a.Task.ID {
		t.Fatalf("reopened replay %+v %v %v %v", recovered, replay, complete, err)
	}
	if err = f.store.DeleteTask(ctx, a.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = f.svc.CreateProjectTaskOnce(ctx, input); err == nil {
		t.Fatal("deleted task recreated")
	}
}

func TestProjectTaskIntakeLegacyAndArchived(t *testing.T) {
	ctx := context.Background()
	f := newLCDialogActionFixture(t, "intake_legacy", nil)
	ctx = context.WithValue(ctx, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: "legacy-msg", Sequence: 2, Goal: "legacy goal"})
	in := CreateTaskInput{RootID: f.rootID, Name: "legacy", Input: "body"}
	old, err := f.svc.CreateProjectTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	got, replay, complete, err := f.svc.CreateProjectTaskOnce(ctx, in)
	if err != nil || !replay || complete || got.Task.ID != old.Task.ID {
		t.Fatalf("legacy replay %+v %v %v %v", got, replay, complete, err)
	}
	if _, err = f.store.db.ExecContext(ctx, `UPDATE tasks SET archived_at=? WHERE id=?`, "2026-01-01T00:00:00Z", old.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = f.svc.CreateProjectTaskOnce(ctx, in); err == nil {
		t.Fatal("archived task returned or recreated")
	}
}

func TestProjectTaskIntakeConcurrentDeduplication(t *testing.T) {
	ctx := context.Background()
	f := newLCDialogActionFixture(t, "intake_concurrent", nil)
	ctx = context.WithValue(ctx, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: "same", Sequence: 0, Goal: "same goal"})
	in := CreateTaskInput{RootID: f.rootID, Name: "task", Input: "original"}
	const n = 8
	type result struct {
		id     string
		replay bool
		err    error
	}
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			d, replay, _, err := f.svc.CreateProjectTaskOnce(ctx, in)
			results <- result{d.Task.ID, replay, err}
		}()
	}
	id := ""
	created := 0
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if id == "" {
			id = r.id
		}
		if r.id != id {
			t.Fatalf("duplicate ids: %s %s", id, r.id)
		}
		if !r.replay {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d times", created)
	}
}

func TestProjectIntakeLaunchIdentityIncludesSelection(t *testing.T) {
	base := ProjectTaskSplit{MessageID: "m", Goal: "g"}
	legacy := newProjectIntakeIdentity("root", base, "n", "body").payload
	launched := base
	launched.Launch = "ordinary"
	if newProjectIntakeIdentity("root", launched, "n", "body").payload == legacy {
		t.Fatal("launch mode lost from identity")
	}
	selected := launched
	selected.Model = "model"
	if newProjectIntakeIdentity("root", selected, "n", "body").payload == newProjectIntakeIdentity("root", launched, "n", "body").payload {
		t.Fatal("selection lost from identity")
	}
}
