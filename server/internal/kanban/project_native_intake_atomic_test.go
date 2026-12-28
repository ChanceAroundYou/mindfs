package kanban

import (
	"context"
	"testing"
)

func TestNativeProjectIntakeAtomicBindingAndReplay(t *testing.T) {
	f := nativeDialogFixture(t, "native-atomic-intake", nil)
	main := f.mainBinding(t)
	ctx := WithProjectTaskSplit(context.Background(), ProjectTaskSplit{MessageID: "original", Sequence: 0, Goal: "goal"})
	in := CreateTaskInput{RootID: f.rootID, Name: "title", Input: "body"}
	first, replay, complete, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err != nil || replay || complete {
		t.Fatalf("create=%+v %v %v %v", first, replay, complete, err)
	}
	bound, found, err := f.svc.ProjectContextForTask(ctx, f.rootID, first.Task.ID)
	if err != nil || !found || bound.Ref != main.Ref || bound.OwnerID != main.OwnerID {
		t.Fatalf("binding=%+v found=%v err=%v", bound, found, err)
	}
	again, replay, complete, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err != nil || !replay || complete || again.Task.ID != first.Task.ID {
		t.Fatalf("replay=%+v %v %v %v", again, replay, complete, err)
	}
}

func TestNativeProjectIntakeRejectsStaleMainAtomically(t *testing.T) {
	f := nativeDialogFixture(t, "native-stale-intake", nil)
	main := f.mainBinding(t)
	main.Revision++
	ctx := WithProjectTaskSplit(context.Background(), ProjectTaskSplit{MessageID: "stale", Sequence: 0})
	var before, after int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, CreateTaskInput{RootID: f.rootID, Name: "stale", Input: "body"}, main); err == nil {
		t.Fatal("stale main accepted")
	}
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&after); err != nil || before != after {
		t.Fatalf("tasks before=%d after=%d err=%v", before, after, err)
	}
}
