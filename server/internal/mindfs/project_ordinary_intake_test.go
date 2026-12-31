package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProjectOrdinaryIntakeLaunchAndReplay(t *testing.T) {
	f := nativeDialogFixture(t, "ordinary-intake", nil)
	f.svc.SetWorkflowNodeRunner(&fakeWorkflowNodeRunner{})
	main := f.mainBinding(t)
	split := ProjectTaskSplit{MessageID: "request", Goal: "only subset", Launch: "ordinary", Agent: "codex", Model: "gpt-6.1-terra"}
	ctx := WithProjectTaskSplit(context.Background(), split)
	in := CreateTaskInput{RootID: f.rootID, Name: "task", Input: "  original request  ", Agent: split.Agent, Model: split.Model}
	first, replay, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err != nil || replay {
		t.Fatalf("create %v %v", replay, err)
	}
	if err = f.svc.SyncBoundProjectTaskIndex(ctx, main, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.StartOrdinaryTask(ctx, f.rootID, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	receipt, ok, err := f.svc.OrdinaryLaunchReceipt(ctx, f.rootID, first.Task.ID)
	if err != nil || !ok || !strings.Contains(receipt.Body, "  original request  ") || !strings.Contains(receipt.Body, "only subset") {
		t.Fatalf("receipt=%+v %v %v", receipt, ok, err)
	}
	second, replay, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err != nil || !replay || second.Task.ID != first.Task.ID {
		t.Fatalf("replay=%+v %v %v", second, replay, err)
	}
	if _, err = f.svc.StartOrdinaryTask(ctx, f.rootID, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	runs, err := f.store.ListRunflowsForTask(ctx, first.Task.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs=%d %v", len(runs), err)
	}
	split.Model = "other"
	changed := WithProjectTaskSplit(ctx, split)
	in.Model = split.Model
	if _, _, _, err = f.svc.CreateBoundProjectTaskOnce(changed, in, main); !errors.Is(err, ErrProjectTaskIntakeConflict) {
		t.Fatalf("changed config: %v", err)
	}
}
