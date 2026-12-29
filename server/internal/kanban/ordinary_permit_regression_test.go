package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

type delayedPermitRunner struct {
	*runtimeRunner
	entered chan struct{}
	proceed chan struct{}
}

func (r *delayedPermitRunner) EnsureWorkflowNodeSession(ctx context.Context, exec WorkflowNodeExecution) (string, error) {
	close(r.entered)
	<-r.proceed
	return r.runtimeRunner.EnsureWorkflowNodeSession(ctx, exec)
}

func TestOrdinaryPermitCancelledWhilePreparingDoesNotDispatchOrRecover(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	runner := &delayedPermitRunner{runtimeRunner: newRuntimeRunner(-1), entered: make(chan struct{}), proceed: make(chan struct{})}
	svc.SetWorkflowNodeRunner(runner)
	later := false
	task, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "test", StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	grantCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() {
		_, err := svc.RunNowWithReceipt(grantCtx, MoveInput{RootID: root.ID, TaskID: task.Task.ID})
		result <- err
	}()
	select {
	case <-runner.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("session preparation did not start")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("grant: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	// While Ensure is still blocked the node is open and normally eligible for
	// recovery; its expired one-time permit must prevent requeueing it.
	plan, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("recovered expired permit: %+v", plan)
	}
	close(runner.proceed)
	waitRuntimeIdle(t, svc, root.ID, task.Task.ID)
	if n := runner.calls(); n != 0 {
		t.Fatalf("dispatched %d times after cancellation", n)
	}
	var dispatched int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM ordinary_permit_dispatches WHERE task_id=?`, task.Task.ID).Scan(&dispatched); err != nil || dispatched != 0 {
		t.Fatalf("dispatch records=%d err=%v", dispatched, err)
	}
	plan, err = svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("recovered expired permit: %+v", plan)
	}
	if err := svc.recoverOrdinaryStarts(ctx, store); err != nil {
		t.Fatal(err)
	}
	if n := runner.calls(); n != 0 {
		t.Fatalf("recovery dispatched %d times", n)
	}
}

func TestOrdinaryPermitRecoveryReleasesSlotBeforeFirstNode(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	svc.SetWorkflowNodeRunner(newRuntimeRunner(-1))
	later := false
	task, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "test", StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = ensurePermitSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err = store.ensureDispatchSchema(ctx); err != nil {
		t.Fatal(err)
	}
	grant := &grantDispatch{ctx: ctx, receipt: make(chan string, 1), store: store, taskID: task.Task.ID}
	permitCtx := context.WithValue(ctx, grantReceiptKey{}, grant)
	if _, err = svc.StartOrdinaryTask(permitCtx, root.ID, task.Task.ID); err != nil {
		t.Fatal(err)
	}
	receipt, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, task.Task.ID)
	if err != nil || !ok {
		t.Fatalf("launch receipt: %+v %v", receipt, err)
	}
	before, err := store.GetTask(ctx, task.Task.ID)
	if err != nil || before.Status != StatusRunning {
		t.Fatalf("before=%+v err=%v", before, err)
	}
	plan, err := svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
	if err != nil || !plan.NeedsUser || len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	after, err := store.GetTask(ctx, task.Task.ID)
	if err != nil || after.Status != StatusPending {
		t.Fatalf("after=%+v err=%v", after, err)
	}
	events, err := store.ListRunflowEvents(ctx, receipt.RunID)
	if err != nil || len(events) != 1 || events[0].Type != "ordinary_permit_not_dispatched" {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	if _, err = svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil); err != nil {
		t.Fatal(err)
	}
	events, err = store.ListRunflowEvents(ctx, receipt.RunID)
	if err != nil || len(events) != 1 {
		t.Fatalf("recovery not idempotent: %+v %v", events, err)
	}
	// An explicit adjudication can settle the old run and start a new one.
	first, err := store.RunflowByID(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range first.Graph.Nodes {
		first.NodeStates[n.ID] = RunflowNodeSuccess
	}
	if err := store.SaveRunflow(ctx, first); err != nil {
		t.Fatal(err)
	}
	next := &Runflow{ID: "later-run", TaskID: task.Task.ID, Revision: 1, Graph: agentGraph("worker")}
	if err := store.CreateRunflowAndSetEngine(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskStatus(ctx, task.Task.ID, StatusRunning, false); err != nil {
		t.Fatal(err)
	}
	held, err := svc.recoverUnhandedOrdinaryPermit(ctx, store, task.Task.ID, next.ID)
	if err != nil || held {
		t.Fatalf("later run held=%v err=%v", held, err)
	}
	_, won, err := store.ClaimRunflowNode(ctx, RunflowNode{ID: "later-node", RunID: next.ID, NodeID: "worker", Status: RunflowNodePending})
	if err != nil || !won {
		t.Fatalf("claim later node: %v %v", won, err)
	}
	plan, err = svc.recoverRunflowsOnStartup(ctx, root.ID, store, nil)
	if err != nil || len(plan.ResumeRunflowNodeIDs) != 1 || plan.ResumeRunflowNodeIDs[0] != "later-node" {
		t.Fatalf("later recovery: %+v %v", plan, err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.Task.ID)
}

func TestOrdinaryPermitRejectsGateBeforeAgent(t *testing.T) {
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	svc.SetWorkflowNodeRunner(newRuntimeRunner(-1))
	later := false
	task, err := svc.CreateOrdinaryTask(ctx, CreateTaskInput{RootID: root.ID, Input: "test", StartImmediately: &later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := `{"version":"v1","workflow_id":"wf","graph":{"nodes":[{"id":"gate","kind":"human_gate"},{"id":"worker","kind":"agent"}],"edges":[{"from":"gate","to":"worker"}]}}`
	_, err = store.db.ExecContext(ctx, `UPDATE message_queue SET payload_json=json_set(payload_json,'$.workflow_choice','specified','$.project_workflow_snapshot',json(?)) WHERE id=?`, snapshot, "project-initial-"+task.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.CheckOneTimeTaskGrantSupported(ctx, root.ID, task.Task.ID); !errors.Is(err, ErrProjectGrantUnsupported) {
		t.Fatalf("preflight=%v", err)
	}
	if _, err = svc.RunNowWithReceipt(ctx, MoveInput{RootID: root.ID, TaskID: task.Task.ID}); !errors.Is(err, ErrProjectGrantUnsupported) {
		t.Fatalf("grant=%v", err)
	}
	if _, ok, err := svc.OrdinaryLaunchReceipt(ctx, root.ID, task.Task.ID); err != nil || ok {
		t.Fatalf("consumed initial instruction: %v %v", ok, err)
	}
}
