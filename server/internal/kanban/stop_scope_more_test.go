package kanban

import (
	"context"
	"errors"
	"testing"
	"time"

	agent "mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
)

var _ StopScopeWorkerRevoker = (*agent.Pool)(nil)

type stopScopeGateRevoker struct{ gate *agenttypes.WorkerGate }

func (r stopScopeGateRevoker) RevokeWorker(id, actor string) (agenttypes.WorkerRevocation, error) {
	return r.gate.Revoke(id, actor)
}

type stopScopeFakeExternal struct {
	confirm map[string]bool
	fact    string
	calls   map[string]int
}

func (f *stopScopeFakeExternal) StopExternalJob(_ context.Context, req StopScopeExternalStop) (bool, string, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[req.JobID]++
	return f.confirm[req.JobID], f.fact, nil
}

func TestLCStopScopeInterrupt(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, comment, reqID := lcStopScopeSetup(t, "interrupt")
	canceller := &runtimeCanceller{}
	svc.SetWorkflowNodeCanceller(canceller)
	req := StopScopeRequest{
		ScopeID: "scope-interrupt", Kind: StopScopeInterrupt, RootID: task.RootID,
		TaskID: task.ID, RunID: run.ID, RunflowNodeID: node.ID, Reason: "打断当前回合",
	}
	res, err := svc.ApplyStopScope(ctx, req)
	if err != nil || !res.Confirmed || res.Scope.State != StopScopeStateConfirmed {
		t.Fatalf("interrupt result = %+v err=%v", res, err)
	}
	if got := canceller.snapshot(); len(got) != 1 || got[0].ID != node.ID {
		t.Fatalf("canceller calls = %+v, want node %s", got, node.ID)
	}
	afterNode, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || afterNode.Status != RunflowNodeRunning {
		t.Fatalf("interrupt must keep node running, got %+v err=%v", afterNode, err)
	}
	afterTask, err := store.GetTask(ctx, task.ID)
	if err != nil || afterTask.Status != StatusRunning {
		t.Fatalf("interrupt must keep task running, got %+v err=%v", afterTask, err)
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, reqID)
	if err != nil || receipt.State != ProjectInboxReceived {
		t.Fatalf("interrupt revoked inbox receipt: %+v err=%v", receipt, err)
	}
	wait, err := store.ProjectWait().GetWait(ctx, "wait-stop-interrupt")
	if err != nil || wait.Status != ProjectWaitStatusWaiting {
		t.Fatalf("interrupt cancelled wait: %+v err=%v", wait, err)
	}
	comments, err := store.ListOpenWorkflowComments(ctx, task.ID)
	if err != nil || len(comments) != 1 || comments[0].CommentID != comment.CommentID {
		t.Fatalf("interrupt blocked open comment: %+v err=%v", comments, err)
	}
	replay, err := svc.ApplyStopScope(ctx, req)
	if err != nil || replay.Scope.ScopeID != req.ScopeID {
		t.Fatalf("interrupt replay = %+v err=%v", replay, err)
	}
	if got := canceller.snapshot(); len(got) != 1 {
		t.Fatalf("interrupt replay called canceller again: %d calls", len(got))
	}
}

func TestLCStopScopeCancelNode(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, _, _ := lcStopScopeSetup(t, "cancel-node")
	canceller := &runtimeCanceller{}
	svc.SetWorkflowNodeCanceller(canceller)
	req := ProjectInboxRequest{
		RequestID: "req-stop-cancel-node-scoped",
		Scope: ProjectInboxScope{RootID: task.RootID, ProjectID: "proj-stop",
			SessionKey: node.SessionKey, TaskID: task.ID},
		Body: "node-scoped backlog", Queue: &QueuedMessage{TargetKind: MessageTargetRouter},
	}
	if _, _, err := store.ProjectInbox().Receive(ctx, req); err != nil {
		t.Fatalf("Receive node-scoped: %v", err)
	}
	res, err := svc.ApplyStopScope(ctx, StopScopeRequest{
		ScopeID: "scope-cancel-node", Kind: StopScopeCancelNode, RootID: task.RootID,
		TaskID: task.ID, RunID: run.ID, RunflowNodeID: node.ID, Reason: "取消节点",
	})
	if err != nil || !res.Confirmed || res.Scope.State != StopScopeStateConfirmed {
		t.Fatalf("cancel_node result = %+v err=%v", res, err)
	}
	afterNode, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || afterNode.Status != RunflowNodeCancelled {
		t.Fatalf("node after cancel_node = %+v err=%v, want cancelled", afterNode, err)
	}
	afterTask, err := store.GetTask(ctx, task.ID)
	if err != nil || afterTask.Status == StatusSuccess || afterTask.Status == StatusCancelled {
		t.Fatalf("cancel_node must keep task nonterminal, got %+v err=%v", afterTask, err)
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, req.RequestID)
	if err != nil || receipt.State != ProjectInboxRevoked {
		t.Fatalf("node-scoped inbox receipt = %+v err=%v, want revoked", receipt, err)
	}
	if _, transitioned, err := store.ProjectInbox().Consume(ctx, ProjectInboxConsume{
		RequestID: req.RequestID, TurnID: "late-node",
		Target: ProjectInboxTarget{RootID: task.RootID, ProjectID: "proj-stop",
			SessionKey: node.SessionKey, TaskID: task.ID},
	}); !errors.Is(err, ErrProjectInboxRevoked) || transitioned {
		t.Fatalf("late node inbox Consume transitioned=%v err=%v", transitioned, err)
	}
	wait, err := store.ProjectWait().GetWait(ctx, "wait-stop-cancel-node")
	if err != nil || wait.Status != ProjectWaitStatusCancelled {
		t.Fatalf("wait after cancel_node = %+v err=%v", wait, err)
	}
	comments, err := store.ListOpenWorkflowComments(ctx, task.ID)
	if err != nil || len(comments) != 0 {
		t.Fatalf("open comments after cancel_node = %+v err=%v", comments, err)
	}
	pending, err := store.MessageQueue().ListPending(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	for _, msg := range pending {
		if msg.NodeRunID != node.ID && msg.NodeID != node.NodeID && msg.TargetSessionKey != node.SessionKey {
			continue
		}
		if msg.State == MessageStateQueued || msg.State == MessageStatePendingPhase {
			t.Fatalf("queued node message survived cancel_node: %+v", msg)
		}
	}
	if got := canceller.snapshot(); len(got) != 1 || got[0].ID != node.ID {
		t.Fatalf("cancel_node canceller calls = %+v", got)
	}
}

func TestLCStopScopeStopRunAndResume(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, _, reqID := lcStopScopeSetup(t, "stop-run")
	canceller := &runtimeCanceller{}
	svc.SetWorkflowNodeCanceller(canceller)
	runner := newRuntimeRunner(-1)
	svc.SetWorkflowNodeRunner(runner)
	res, err := svc.ApplyStopScope(ctx, StopScopeRequest{
		ScopeID: "scope-stop-run", Kind: StopScopeStopRun, RootID: task.RootID,
		TaskID: task.ID, RunID: run.ID, Reason: "停止本轮",
	})
	if err != nil || !res.Confirmed || res.Scope.State != StopScopeStateConfirmed {
		t.Fatalf("stop_run result = %+v err=%v", res, err)
	}
	afterTask, err := store.GetTask(ctx, task.ID)
	if err != nil || afterTask.Status != StatusPending {
		t.Fatalf("task after stop_run = %+v err=%v, want pending", afterTask, err)
	}
	afterNode, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || afterNode.Status != RunflowNodeCancelled {
		t.Fatalf("node after stop_run = %+v err=%v, want cancelled", afterNode, err)
	}
	lcStopScopeAssertRevoked(t, store, task.RootID, task.ID, reqID, "wait-stop-stop-run", "", "stop_run")
	if got := canceller.snapshot(); len(got) != 1 || got[0].ID != node.ID {
		t.Fatalf("stop_run canceller calls = %+v", got)
	}
	// Old identity cannot claim/prepare/run an attempt while the round is sealed.
	stale := RunflowNode{ID: "old-attempt-stop-run", RunID: run.ID, NodeID: node.NodeID, Status: RunflowNodePending}
	_, err = svc.RunWorkflowNodeAttempt(ctx, store, &run,
		WorkflowNode{ID: "node-1", Kind: NodeKindAgent, Params: map[string]any{"prompt": "old"}}, stale)
	if !errors.Is(err, ErrStopScopeSealed) {
		t.Fatalf("old attempt error = %v, want ErrStopScopeSealed", err)
	}
	if runner.calls() != 0 {
		t.Fatalf("old attempt ran runner %d times while sealed", runner.calls())
	}
	if _, err := svc.Resume(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "继续"}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	idleCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := svc.WaitRunflowIdle(idleCtx, task.RootID, task.ID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	if runner.calls() != 1 {
		t.Fatalf("runner calls after resume = %d, want 1", runner.calls())
	}
	status, err := svc.StopScopeStatus(ctx, task.RootID, "scope-stop-run")
	if err != nil || status.Scope.State != StopScopeStateReauthorized {
		t.Fatalf("stop_run scope after resume = %+v err=%v, want reauthorized", status.Scope, err)
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	var sawNewSuccess bool
	for _, row := range rows {
		if row.NodeID == node.NodeID && row.ExecutionGen > node.ExecutionGen && row.Status == RunflowNodeSuccess {
			sawNewSuccess = true
		}
	}
	if !sawNewSuccess {
		t.Fatalf("resumed attempt did not produce a new-generation success: %+v", rows)
	}
}

func TestLCStopScopeCancelTaskLateReply(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, _, reqID := lcStopScopeSetup(t, "cancel-task-late")
	canceller := &runtimeCanceller{}
	svc.SetWorkflowNodeCanceller(canceller)
	runner := newRuntimeRunner(0)
	svc.SetWorkflowNodeRunner(runner)
	req := StopScopeRequest{
		ScopeID: "scope-cancel-task", Kind: StopScopeCancelTask, RootID: task.RootID,
		TaskID: task.ID, RunID: run.ID, Reason: "取消任务",
	}
	res, err := svc.ApplyStopScope(ctx, req)
	if err != nil || !res.Confirmed || res.Scope.State != StopScopeStateConfirmed {
		t.Fatalf("cancel_task result = %+v err=%v", res, err)
	}
	afterTask, err := store.GetTask(ctx, task.ID)
	if err != nil || afterTask.Status != StatusCancelled {
		t.Fatalf("task after cancel_task = %+v err=%v, want cancelled", afterTask, err)
	}
	afterNode, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || afterNode.Status != RunflowNodeCancelled {
		t.Fatalf("node after cancel_task = %+v err=%v, want cancelled", afterNode, err)
	}
	lcStopScopeAssertRevoked(t, store, task.RootID, task.ID, reqID, "wait-stop-cancel-task-late", "", "cancel_task")
	terminal, err := svc.StopScopeStatus(ctx, task.RootID, "terminal:"+task.ID)
	if err != nil || terminal.Scope.State != StopScopeStateConfirmed || !terminal.Scope.Terminal {
		t.Fatalf("terminal scope = %+v err=%v, want confirmed terminal", terminal.Scope, err)
	}
	// Replaying the same scope is idempotent; late reply cannot revive node/task.
	if replay, err := svc.ApplyStopScope(ctx, req); err != nil || replay.Scope.ScopeID != req.ScopeID {
		t.Fatalf("cancel_task replay = %+v err=%v", replay, err)
	}
	if got := canceller.snapshot(); len(got) != 1 {
		t.Fatalf("cancel_task replay called canceller again: %d", len(got))
	}
	_, err = svc.finishWorkflowNodeAttempt(ctx, store, &run,
		WorkflowNode{ID: "node-1", Kind: NodeKindAgent, Params: map[string]any{"prompt": "x"}},
		node, RunflowNodeSuccess, WorkflowEventNodeSucceeded, map[string]any{"summary": "late"}, "late")
	if !errors.Is(err, ErrStopScopeSealed) {
		t.Fatalf("late finish error = %v, want ErrStopScopeSealed", err)
	}
	rowAfter, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || rowAfter.Status != RunflowNodeCancelled {
		t.Fatalf("late reply changed row = %+v err=%v", rowAfter, err)
	}
	taskAfter, err := store.GetTask(ctx, task.ID)
	if err != nil || taskAfter.Status != StatusCancelled {
		t.Fatalf("late reply changed task = %+v err=%v", taskAfter, err)
	}
	if runner.calls() != 0 {
		t.Fatalf("runner calls = %d, want 0", runner.calls())
	}
}

func TestLCStopScopeExternalJobControl(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "external-job"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	for _, job := range []StopScopeExternalJobRecord{
		{JobID: "job-unconfirmed", RootID: root.ID, TaskID: task.ID, Resource: "gpu:0"},
		{JobID: "job-confirmed", RootID: root.ID, TaskID: task.ID, Resource: "cpu:1"},
	} {
		if err := svc.RegisterStopScopeExternalJob(ctx, job); err != nil {
			t.Fatalf("RegisterStopScopeExternalJob(%s): %v", job.JobID, err)
		}
	}
	ctrl := &stopScopeFakeExternal{confirm: map[string]bool{"job-confirmed": true}, fact: "controller stopped"}
	svc.SetStopScopeExternalController(root.ID, ctrl)
	req := StopScopeRequest{
		ScopeID: "scope-ext-unconfirmed", Kind: StopScopeExternalJob, RootID: root.ID,
		TaskID: task.ID, ExternalJobID: "job-unconfirmed", Reason: "停止外部计算",
	}
	res, err := svc.ApplyStopScope(ctx, req)
	if err != nil || res.Confirmed || res.Scope.State != StopScopeStateSealed {
		t.Fatalf("unconfirmed external result = %+v err=%v", res, err)
	}
	if len(res.UnconfirmedResources) != 1 || res.UnconfirmedResources[0] != "gpu:0" {
		t.Fatalf("unconfirmed resources = %v, want gpu:0 held", res.UnconfirmedResources)
	}
	if ctrl.calls["job-unconfirmed"] != 1 {
		t.Fatalf("external controller calls = %d, want 1", ctrl.calls["job-unconfirmed"])
	}
	if replay, err := svc.ApplyStopScope(ctx, req); err != nil || replay.Confirmed {
		t.Fatalf("external replay = %+v err=%v", replay, err)
	}
	if ctrl.calls["job-unconfirmed"] != 1 {
		t.Fatalf("external replay re-sent stop: calls=%d", ctrl.calls["job-unconfirmed"])
	}
	jobs, err := svc.ListStopScopeExternalJobs(ctx, root.ID, task.ID)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("ListStopScopeExternalJobs = %+v err=%v", jobs, err)
	}
	jobByID := map[string]StopScopeExternalJobRecord{}
	for _, job := range jobs {
		jobByID[job.JobID] = job
	}
	unconfirmed := jobByID["job-unconfirmed"]
	if unconfirmed.State != "unconfirmed" || !unconfirmed.ResourceHeld || unconfirmed.Confirmed || unconfirmed.Fact == "" {
		t.Fatalf("unconfirmed job fact = %+v", unconfirmed)
	}
	// Management register must not restart a held/unconfirmed job.
	if err := svc.RegisterStopScopeExternalJob(ctx, StopScopeExternalJobRecord{
		JobID: "job-unconfirmed", RootID: root.ID, TaskID: task.ID, Resource: "gpu:0", State: "running",
	}); err != nil {
		t.Fatalf("re-register unconfirmed job: %v", err)
	}
	jobs, _ = svc.ListStopScopeExternalJobs(ctx, root.ID, task.ID)
	for _, job := range jobs {
		if job.JobID == "job-unconfirmed" && (job.State != "unconfirmed" || !job.ResourceHeld) {
			t.Fatalf("management register restarted unconfirmed job: %+v", job)
		}
	}
	okReq := StopScopeRequest{
		ScopeID: "scope-ext-confirmed", Kind: StopScopeExternalJob, RootID: root.ID,
		TaskID: task.ID, ExternalJobID: "job-confirmed", Reason: "停止外部计算",
	}
	okRes, err := svc.ApplyStopScope(ctx, okReq)
	if err != nil || !okRes.Confirmed || okRes.Scope.State != StopScopeStateConfirmed {
		t.Fatalf("confirmed external result = %+v err=%v", okRes, err)
	}
	jobs, _ = svc.ListStopScopeExternalJobs(ctx, root.ID, task.ID)
	for _, job := range jobs {
		if job.JobID == "job-confirmed" && (job.State != "stopped" || job.ResourceHeld || !job.Confirmed) {
			t.Fatalf("confirmed job = %+v, want released", job)
		}
	}
	taskAfter, err := store.GetTask(ctx, task.ID)
	if err != nil || taskAfter.Status != StatusRunning {
		t.Fatalf("external job control changed task status = %+v err=%v", taskAfter, err)
	}
	// Cancel task must also retain an unconfirmed external resource fact.
	cancelDetail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "external-on-cancel"})
	if err != nil {
		t.Fatalf("CreateTask cancel: %v", err)
	}
	if err := svc.RegisterStopScopeExternalJob(ctx, StopScopeExternalJobRecord{
		JobID: "job-cancel-held", RootID: root.ID, TaskID: cancelDetail.Task.ID, Resource: "tpu:0",
	}); err != nil {
		t.Fatalf("register cancel job: %v", err)
	}
	cancelRes, err := svc.ApplyStopScope(ctx, StopScopeRequest{
		ScopeID: "scope-cancel-with-job", Kind: StopScopeCancelTask, RootID: root.ID,
		TaskID: cancelDetail.Task.ID, Reason: "取消含外部作业任务",
	})
	if err != nil || cancelRes.Confirmed {
		t.Fatalf("cancel task with unconfirmed external = %+v err=%v", cancelRes, err)
	}
	if len(cancelRes.UnconfirmedResources) != 1 || cancelRes.UnconfirmedResources[0] != "tpu:0" {
		t.Fatalf("cancel unconfirmed resources = %v, want tpu:0", cancelRes.UnconfirmedResources)
	}
}

func TestLCStopScopeReplayAndOwnership(t *testing.T) {
	ctx := context.Background()
	store, svc, task, run, node, _, _ := lcStopScopeSetup(t, "replay-owner")
	cancel := &runtimeCanceller{}
	svc.SetWorkflowNodeCanceller(cancel)
	req := StopScopeRequest{ScopeID: "scope-replay", Kind: StopScopeInterrupt, RootID: task.RootID,
		TaskID: task.ID, RunID: run.ID, RunflowNodeID: node.ID}
	_, err := svc.ApplyStopScope(ctx, req)
	must(t, err, "interrupt")
	other := req
	other.Kind = StopScopeCancelNode
	if _, err := svc.ApplyStopScope(ctx, other); !errors.Is(err, ErrStopScopeInvalid) {
		t.Errorf("changed scope accepted: %v", err)
	}
	if _, err := svc.stopScopeRunForTask(ctx, store, "another-task", run.ID); !errors.Is(err, ErrStopScopeInvalid) {
		t.Errorf("run ownership missing: %v", err)
	}
	other = req
	other.ScopeID = "stale"
	other.ExecutionGen = node.ExecutionGen + 1
	if _, err := svc.ApplyStopScope(ctx, other); !errors.Is(err, ErrStopScopeInvalid) {
		t.Errorf("stale generation accepted: %v", err)
	}
	if got := len(cancel.snapshot()); got != 1 {
		t.Errorf("interrupts=%d, want 1", got)
	}
}
