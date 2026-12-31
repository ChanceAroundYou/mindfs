package mindfs

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestOrdinaryDeferredConcurrentLaunchAndReceipt(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	svc.SetWorkflowNodeRunner(&fakeWorkflowNodeRunner{})
	later := false
	d, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: " initial ", StartImmediately: &later, Model: "gpt-6.1-terra"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := "project-initial-" + d.Task.ID
	if _, err := store.db.ExecContext(ctx, `UPDATE message_queue SET body=? WHERE id=?`, " edited \n", id); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := svc.StartOrdinaryTask(ctx, root.ID, d.Task.ID); errs <- e }()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	receipt, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, d.Task.ID)
	if err != nil || !ok {
		t.Fatalf("receipt=%+v ok=%v err=%v", receipt, ok, err)
	}
	if receipt.Body != " edited \n" || receipt.MessageID != id {
		t.Fatalf("receipt %+v", receipt)
	}
	run, err := store.RunflowByID(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.GraphHash != receipt.GraphHash || len(run.Graph.Nodes) != 1 || run.Graph.Nodes[0].Params["agent"] != "codex" || run.Graph.Nodes[0].Params["model"] != "gpt-6.1-terra" || run.Graph.Nodes[0].Params["prompt"] != "{previous_input}" {
		t.Fatalf("run %+v", run)
	}
	runs, err := store.ListRunflowsForTask(ctx, d.Task.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs=%d err=%v", len(runs), err)
	}
}

func TestOrdinaryCancelledAndMissingExecutor(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	later := false
	d, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "initial", StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := activity.CancelTaskMessage(ctx, d.Task.ID, "project-initial-"+d.Task.ID, root.ID); err != nil || !ok {
		t.Fatalf("cancel=%v err=%v", ok, err)
	}
	if handled, err := svc.StartOrdinaryTask(ctx, root.ID, d.Task.ID); !handled || err == nil || !strings.Contains(err.Error(), "missing or cancelled") {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	d, err = svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "do work"}, nil)
	if d.Task.ID == "" || err == nil || !strings.Contains(err.Error(), "executor") {
		t.Fatalf("task=%+v err=%v", d.Task, err)
	}
}

func TestOrdinaryDeferredSelectionAndResume(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	later := false
	in := CreateTaskInput{RootID: root.ID, Input: "review", Agent: "codex", StartImmediately: &later}
	d, err := svc.CreateOrdinaryTask(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE message_queue SET payload_json=json_set(payload_json,'$.agent','claude') WHERE task_id=?", d.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunNow(ctx, MoveInput{RootID: root.ID, TaskID: d.Task.ID}); err == nil || !strings.Contains(err.Error(), "selection changed") {
		t.Fatalf("changed selection: %v", err)
	}
	d, err = svc.CreateOrdinaryTask(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	move := MoveInput{RootID: root.ID, TaskID: d.Task.ID}
	defer func() { close(runner.release); waitRuntimeIdle(t, svc, root.ID, d.Task.ID) }()
	if _, err = svc.Pause(ctx, move); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunNow(ctx, move); err == nil {
		t.Fatal("a plain start released a paused task")
	}
	if _, err = svc.Resume(ctx, move); err != nil {
		t.Fatal(err)
	}
	waitRuntimeStarted(t, runner)
	if _, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, d.Task.ID); !ok || err != nil {
		t.Fatalf("resume lost ordinary launch: %v", err)
	}
}

func TestOrdinarySpecifiedProfileConflict(t *testing.T) {
	svc, root := newTestService(t, nil)
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{ID: "one", Kind: NodeKindAgent, Params: map[string]any{"agent": "claude", "prompt": "review"}}}}
	v := WorkflowVersion{WorkflowID: "ice", Version: "ice:draft-r1", Graph: graph}
	d, err := svc.CreateOrdinaryTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "review", Agent: "codex", WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: v.Version, ProjectWorkflowSnapshot: &v}, nil)
	if err == nil || !strings.Contains(err.Error(), "selected execution profile") || d.Task.ID != "" {
		t.Fatalf("wrong worker accepted: %q %v", d.Task.ID, err)
	}
}
