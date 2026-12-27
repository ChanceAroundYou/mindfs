package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCGrantStartReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("work"), "run-receipt")
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, root.ID, task.ID) }()
	in := MoveInput{RootID: root.ID, TaskID: task.ID}
	if err := svc.CheckOneTimeTaskGrantSupported(ctx, root.ID, task.ID); err != nil {
		t.Fatalf("existing workflow rejected: %v", err)
	}
	id, err := svc.RunNowWithReceipt(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	waitRuntimeStarted(t, runner)
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].StartedAt.IsZero() {
		t.Fatalf("receipt %q rows=%+v err=%v", id, rows, err)
	}
	if again, err := svc.RunNowWithReceipt(ctx, in); err == nil || again != "" {
		t.Fatalf("active driver accepted twice: %q %v", again, err)
	}
}

func TestLCGrantNoRouterPreservesDeferredMessage(t *testing.T) {
	svc, root := newTestService(t, nil)
	start := false
	task, err := svc.CreateTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "wait for router", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := svc.RunNowWithReceipt(t.Context(), MoveInput{RootID: root.ID, TaskID: task.Task.ID}); err == nil || id != "" {
		t.Fatalf("unavailable router receipt=%q %v", id, err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil || !payload.Deferred {
		t.Fatalf("deferred lost: %+v %v", payload, err)
	}
}

func TestLCGrantDeferredReceipt(t *testing.T) {
	svc, root := newTestService(t, nil)
	agent := &scriptedRouterAgent{calls: []scriptedRouterCall{{tool: "router_say", args: map[string]any{"body": "received"}}}}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	router := svc.RouterServiceForRoot(root.ID)
	router.legacyModelForTest = true
	t.Cleanup(router.Close)
	start := false
	task, err := svc.CreateTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "deferred test", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	in := MoveInput{RootID: root.ID, TaskID: task.Task.ID}
	id, err := svc.RunNowWithReceipt(t.Context(), in)
	waitRouterLaneIdle(t, router, in.TaskID, true)
	if err != nil || id != "msg:"+msg.ID {
		t.Fatalf("receipt=%q want msg:%s err=%v", id, msg.ID, err)
	}
	if again, err := svc.RunNowWithReceipt(t.Context(), in); err == nil || again != "" {
		t.Fatalf("duplicate %q %v", again, err)
	}
	if _, ok := agent.lastPrompt(); !ok {
		t.Fatal("no Router turn")
	}
}

func TestRunNowWithReceiptWaitsForProjectAssignment(t *testing.T) {
	svc, root := newTestService(t, nil)
	agent := &scriptedRouterAgent{}
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
	svc.SetRouterAgent(agent)
	router := svc.RouterServiceForRoot(root.ID)
	t.Cleanup(router.Close)
	start := false
	task, err := svc.CreateTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "queued until project", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	id, err := svc.RunNowWithReceipt(t.Context(), MoveInput{RootID: root.ID, TaskID: task.Task.ID})
	if id != "" || !errors.Is(err, ErrProjectInstructionPending) {
		t.Fatalf("receipt=%q err=%v", id, err)
	}
	retained := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	if retained.ID != msg.ID {
		t.Fatalf("message changed: %+v", retained)
	}
	if _, ok := agent.lastPrompt(); ok {
		t.Fatal("retired task router ran")
	}
}

func TestOneTimeTaskGrantUnsupportedRetainsDeferredMessage(t *testing.T) {
	svc, root := newTestService(t, nil)
	start := false
	task, err := svc.CreateTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "project instruction", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	if err := svc.CheckOneTimeTaskGrantSupported(t.Context(), root.ID, task.Task.ID); !errors.Is(err, ErrProjectGrantUnsupported) {
		t.Fatalf("unsupported grant error=%v", err)
	}
	retained := onlyQueuedTaskMessage(t, svc, root.ID, task.Task.ID)
	if retained.ID != msg.ID {
		t.Fatalf("deferred message changed: %+v", retained)
	}
	payload, err := decodeTaskMessagePayload(retained.PayloadJSON)
	if err != nil || !payload.Deferred {
		t.Fatalf("deferred=%t err=%v", payload.Deferred, err)
	}
}
