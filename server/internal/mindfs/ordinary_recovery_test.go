package mindfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOrdinaryPermitStartsWorkerOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	svc, root := newTestService(t, nil)
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	later := false
	d, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{Input: "turn one", RootID: root.ID, StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, root.ID, id) }()
	if err := svc.CheckOneTimeTaskGrantSupported(ctx, root.ID, id); err != nil {
		t.Fatal(err)
	}
	in := MoveInput{RootID: root.ID, TaskID: id}
	node, err := svc.RunNowWithReceipt(ctx, in)
	if err != nil || node == "" {
		t.Fatalf("receipt=%q err=%v", node, err)
	}
	waitRuntimeStarted(t, runner)
	receipt, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, id)
	if err != nil || !ok {
		t.Fatalf("receipt %+v %v", receipt, err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	n, err := store.RunflowNodeByID(ctx, node)
	if err != nil || n.RunID != receipt.RunID || n.StartedAt.IsZero() {
		t.Fatalf("node=%+v err=%v", n, err)
	}
	if _, err = svc.RunNowWithReceipt(ctx, in); !errors.Is(err, ErrNoGrantDispatch) {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestOrdinaryRecoveryAndHistory(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	later := false
	held, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{Input: "later", RootID: root.ID, StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a committed instruction that has not reached a configured worker.
	card, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{Input: "recover", RootID: root.ID}, nil)
	if err == nil || card.Task.ID == "" {
		t.Fatalf("expected retained failed dispatch: %v", err)
	}
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	id := card.Task.ID
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, root.ID, id) }()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.recoverOrdinaryStarts(ctx, store); err != nil {
		t.Fatal(err)
	}
	waitRuntimeStarted(t, runner)
	if err = svc.recoverOrdinaryStarts(ctx, store); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, held.Task.ID); ok || err != nil {
		t.Fatal("deferred task started", err)
	}
	msgs, err := svc.TaskConversation(ctx, root.ID, id, 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "recover" || msgs[0].Role != "user" {
		t.Fatalf("history %+v err=%v", msgs, err)
	}
	msgs, err = svc.TaskConversation(ctx, root.ID, id, 1, 10)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("history page=%+v err=%v", msgs, err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	body, at, err := projectUserMessageTx(ctx, tx, id, "project-initial-"+id)
	if err != nil || body != "recover" || parseRouterTime(at).IsZero() {
		t.Fatalf("request=%q at=%s err=%v", body, at, err)
	}
}

func TestOrdinaryPermitCapacityAndCheckIdentity(t *testing.T) {
	f := nativeDialogFixture(t, "ordinary-receipt", nil)
	ctx := t.Context()
	main := f.binds["main"]
	svc := f.svc
	svc.SetApprovalUserProvider(func() string { return "owner" })
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	later := false
	d, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: f.rootID, Input: "investigate", StartImmediately: &later}, &main)
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, f.rootID, id) }()
	if err = svc.SetProjectExecLimit(ctx, f.rootID, f.ref.ProjectID, 1); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpdateTaskStatus(ctx, f.tasks["task-a"], StatusRunning, false); err != nil {
		t.Fatal(err)
	}
	move := MoveInput{RootID: f.rootID, TaskID: id}
	if _, err = svc.RunNowWithReceipt(ctx, move); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("full: %v", err)
	}
	var n int
	if err = f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM project_exec_queue WHERE task_id=?", id).Scan(&n); err != nil || n != 0 {
		t.Fatal("one-time start left in queue", n, err)
	}
	if _, ok, err := svc.OrdinaryLaunchReceipt(ctx, f.rootID, id); err != nil || ok {
		t.Fatal("full start consumed", err)
	}
	if err = f.store.UpdateTaskStatus(ctx, f.tasks["task-a"], StatusPending, false); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunNowWithReceipt(ctx, move); err != nil {
		t.Fatal(err)
	}
	waitRuntimeStarted(t, runner)
	r, ok, err := svc.OrdinaryLaunchReceipt(ctx, f.rootID, id)
	if err != nil || !ok {
		t.Fatal(err)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.store.RunflowByID(ctx, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if src, err := svc.ordinaryCheckSource(ctx, state, run); err != nil || src != r.MessageID {
		t.Fatalf("check source=%q err=%v", src, err)
	}
	state.Generation++
	if _, err = svc.ordinaryCheckSource(ctx, state, run); err == nil {
		t.Fatal("stale generation accepted")
	}
	state.Generation--
	run.GraphHash = "changed"
	if _, err = svc.ordinaryCheckSource(ctx, state, run); err == nil {
		t.Fatal("changed graph accepted")
	}
}

func TestOrdinaryRecoveryAfterExplicitResumeBeforeFirstNode(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	later := false
	d, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "continue", StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	if _, err = svc.Pause(ctx, MoveInput{RootID: root.ID, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := store.MessageQueue().GetMessage(ctx, "project-initial-"+id)
	if err != nil || msg.State != MessageStateBlocked {
		t.Fatalf("paused instruction: %s %v", msg.State, err)
	}
	if err = ensureOrdinarySchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	// Commit the resume transaction without attaching an executor, simulating
	// exit immediately before the driver starts.
	activity := &ActivityService{tasks: store}
	launch := context.WithValue(ctx, ordinaryLaunchKey{}, &ordinaryLaunch{message: msg})
	run, err := activity.persistBuiltInRun(launch, d.Task, msg.Body, msg.ID, nil, TurnSelection{Agent: "codex"}, routeLaunchRunID("ordinary:"+id, 0))
	if err != nil {
		t.Fatal(err)
	}
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, root.ID, id) }()
	if err = svc.recoverOrdinaryStarts(ctx, store); err != nil {
		t.Fatal(err)
	}
	waitRuntimeStarted(t, runner)
	runs, err := store.ListRunflowsForTask(ctx, id)
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("unexpected runs: %v %v", runs, err)
	}
}
