package mindfs

import (
	"context"
	"fmt"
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
	if _, err := f.store.db.Exec(`UPDATE project_contexts SET revision=revision+1 WHERE project_id=? AND context_key='project-main'`, main.ProjectID); err != nil {
		t.Fatal(err)
	}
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

func TestNativeProjectIntakeBindingFailureRollsBack(t *testing.T) {
	f := nativeDialogFixture(t, "native-rollback-intake", nil)
	main := f.mainBinding(t)
	ctx := WithProjectTaskSplit(context.Background(), ProjectTaskSplit{MessageID: "atomic-fault", Sequence: 0})
	if _, err := f.store.db.Exec(`CREATE TRIGGER fail_intake_binding BEFORE INSERT ON project_contexts WHEN NEW.task_id<>'' BEGIN SELECT RAISE(ABORT,'injected binding failure'); END`); err != nil {
		t.Fatal(err)
	}
	var before, after int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, CreateTaskInput{RootID: f.rootID, Name: "x", Input: "y"}, main); err == nil {
		t.Fatal("expected binding failure")
	}
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&after); err != nil || before != after {
		t.Fatalf("tasks before=%d after=%d err=%v", before, after, err)
	}
	var intents int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM project_task_intakes`).Scan(&intents); err != nil || intents != 0 {
		t.Fatalf("intents=%d err=%v", intents, err)
	}
}

func TestNativeProjectIntakeFindsOriginalProposal(t *testing.T) {
	f := nativeDialogFixture(t, "native-proposal-intake", nil)
	main := f.mainBinding(t)
	ctx := context.Background()
	taskID := "task-existing"
	instruction := "original instruction"
	body := fmt.Sprintf("请为当前任务 task_id=%s 提出工作流。只向 router_start_runflow 提交该任务，根据实际回执继续。任务要求如下。\n%s", taskID, instruction)
	_, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: main.RootID, Ref: main.Ref, OwnerID: main.OwnerID, ContextKey: main.ContextKey, Origin: ProjectDialogOriginUser, Source: "pilot", Timeline: "task-" + taskID, ClientMessageID: "pilot-existing", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	found, err := f.svc.ProjectTaskIntakeProposalExists(ctx, main, taskID, instruction)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	found, err = f.svc.ProjectTaskIntakeProposalExists(ctx, main, taskID, "different")
	if err != nil || found {
		t.Fatalf("wrong instruction found=%v err=%v", found, err)
	}
}

func TestNativeProjectIntakeWorktreeFailureKeepsBoundIdentity(t *testing.T) {
	f := nativeDialogFixture(t, "native-worktree-intake", nil)
	f.svc.Runner = nil
	main := f.mainBinding(t)
	ctx := WithProjectTaskSplit(context.Background(), ProjectTaskSplit{MessageID: "worktree-fault", Sequence: 0})
	in := CreateTaskInput{RootID: f.rootID, Name: "worktree", Input: "body", CreateWorktree: true}
	first, replay, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err == nil || replay || first.Task.ID == "" {
		t.Fatalf("first=%+v replay=%v err=%v", first, replay, err)
	}
	binding, found, err := f.svc.ProjectContextForTask(ctx, f.rootID, first.Task.ID)
	if err != nil || !found || binding.Ref != main.Ref {
		t.Fatalf("binding=%+v found=%v err=%v", binding, found, err)
	}
	second, replay, _, err := f.svc.CreateBoundProjectTaskOnce(ctx, in, main)
	if err == nil || !replay || second.Task.ID != first.Task.ID {
		t.Fatalf("second=%+v replay=%v err=%v", second, replay, err)
	}
}
