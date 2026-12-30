package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

type scriptedWorkflowNodeRunner struct {
	ensureCalls int
	runCalls    int
	execs       []WorkflowNodeExecution
	outcomes    []WorkflowNodeResult
	errs        []error
	// onRun 在返回结果前执行，用来模拟 agent 真实改动/提交工作区。
	onRun func(WorkflowNodeExecution) error
}

func (r *scriptedWorkflowNodeRunner) EnsureWorkflowNodeSession(_ context.Context, _ WorkflowNodeExecution) (string, error) {
	r.ensureCalls++
	return "wf-attempt-session", nil
}

func (r *scriptedWorkflowNodeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.execs = append(r.execs, exec)
	if r.onRun != nil {
		if err := r.onRun(exec); err != nil {
			return WorkflowNodeResult{}, err
		}
	}
	i := r.runCalls
	r.runCalls++
	if i < len(r.errs) && r.errs[i] != nil {
		return WorkflowNodeResult{}, r.errs[i]
	}
	if i < len(r.outcomes) {
		return r.outcomes[i], nil
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
}

func newWorkflowAttemptFixture(t *testing.T, taskID, runID string) (*TaskStore, *Service, *Runflow, WorkflowNode) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("wf-attempt-root", "wf-attempt-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}}
	run := &Runflow{ID: runID, TaskID: taskID, Revision: 1,
		Graph: WorkflowDefinition{
			Defaults: &WorkflowDefaults{Model: "sonnet"},
			Nodes:    []WorkflowNode{node},
		}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	svc := NewService(testRoots{root: root})
	cleanupTestService(t, svc)
	// Agent 节点默认写工作区（D10）。没有 app 级共享 gate 时按设计 fail closed，
	// 所以这个 fixture 必须注入一把，否则测到的是「没配 gate」而不是执行逻辑。
	svc.SetWriterGate(NewWriterGate())
	return store, svc, run, node
}

func attemptRunflowNode(runID string) RunflowNode {
	return RunflowNode{ID: "nr-build-1", RunID: runID, NodeID: "build", LoopPath: "", Iteration: 1, Status: RunflowNodePending}
}

func TestWorkflowNodeAttemptFailingRunnerProjectsFail(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-fail-task", "wf-fail-run")
	runner := &scriptedWorkflowNodeRunner{errs: []error{errors.New("agent transport down")}}
	svc.SetWorkflowNodeRunner(runner)

	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err == nil || !strings.Contains(err.Error(), "agent transport down") {
		t.Fatalf("RunWorkflowNodeAttempt err = %v, want transport failure", err)
	}
	if runner.runCalls != 1 {
		t.Fatalf("runner called %d times, want exactly 1", runner.runCalls)
	}
	final, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if final.Status != RunflowNodeFail || final.FinishedAt.IsZero() {
		t.Fatalf("node run = %#v, want fail with finished_at", final)
	}
	if final.SessionKey != "wf-attempt-session" {
		t.Fatalf("node run session = %q, want bound before the turn", final.SessionKey)
	}
	if reason, _ := final.Output["error"].(string); !strings.Contains(reason, "agent transport down") {
		t.Fatalf("node run output = %#v, want retained error", final.Output)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	// 一轮失败不等于任务结束：失败证据留在 RunflowNode 输出与账本里，任务行回到
	// 待审核等用户决定（继续追问 / 收口），不写 fail 终态（2026-11-19 用户现场）。
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want pending (a failed round is handed back for review)", task.Status)
	}
	// 对话流归 Router：节点终态不新开活动行；失败原因留在 RunflowNode 输出里，
	// 由 Router 在结算这一轮回复时带上。
	acts, err := store.ListActivities(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(acts) != 0 {
		t.Fatalf("activities = %#v, want none (node terminal must not write conversation rows)", acts)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	var types []string
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	want := []string{WorkflowEventNodeQueued, WorkflowEventNodeStarted, WorkflowEventNodeSessionBound, WorkflowEventNodeFailed}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("ledger = %v, want %v", types, want)
	}
}

func TestWorkflowNodeAttemptBlockedAndSilentRemainPending(t *testing.T) {
	cases := []struct {
		name    string
		outcome WorkflowNodeOutcome
		reason  string
		event   string
	}{
		{"blocked", WorkflowNodeBlocked, "训练仍在执行", WorkflowEventNodeBlocked},
		{"silent", WorkflowNodeSilent, "没有回报完成", WorkflowEventNodeSilent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, svc, run, node := newWorkflowAttemptFixture(t, "wf-"+tc.name+"-task", "wf-"+tc.name+"-run")
			runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: tc.outcome, Reason: tc.reason}}}
			svc.SetWorkflowNodeRunner(runner)

			got, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID))
			if err != nil {
				t.Fatalf("RunWorkflowNodeAttempt: %v", err)
			}
			if got.Status != RunflowNodePending {
				t.Fatalf("node run status = %q, want pending (never success)", got.Status)
			}
			if got.Output["outcome"] != string(tc.outcome) || got.Output["reason"] != tc.reason {
				t.Fatalf("node output = %#v, want outcome/reason", got.Output)
			}
			fresh, err := store.RunflowByID(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if ready, _, err := EngineReadyNodes(fresh); err != nil || len(ready) != 0 {
				t.Fatalf("automatic replay: %v %v", ready, err)
			}
			if err := checkNodeResumePath(fresh, node.ID); err != nil {
				t.Fatal(err)
			}
			task, err := store.GetTask(ctx, run.TaskID)
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if task.Status != StatusPending {
				t.Fatalf("task status = %q, want pending", task.Status)
			}
			// 节点终态不写对话行：原因保留在 RunflowNode 输出里，Router 结算时带上。
			acts, err := store.ListActivities(ctx, run.TaskID)
			if err != nil {
				t.Fatalf("ListActivities: %v", err)
			}
			if len(acts) != 0 {
				t.Fatalf("activities = %#v, want none (node terminal must not write conversation rows)", acts)
			}
			events, err := store.ListRunflowEvents(ctx, run.ID)
			if err != nil {
				t.Fatalf("ListRunflowEvents: %v", err)
			}
			last := events[len(events)-1]
			if last.Type != tc.event {
				t.Fatalf("last ledger event = %q, want %q", last.Type, tc.event)
			}
		})
	}
}

func TestWorkflowNodeAttemptDispatchesExactlyOnceAcrossRetries(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-once-task", "wf-once-run")
	runner := &scriptedWorkflowNodeRunner{outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}}}
	svc.SetWorkflowNodeRunner(runner)
	nr := attemptRunflowNode(run.ID)

	first, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, nr)
	if err != nil {
		t.Fatalf("first attempt: %v", err)
	}
	if first.Status != RunflowNodeSuccess {
		t.Fatalf("first attempt status = %q, want success", first.Status)
	}
	// 重试同一个 key 必须落到已有行，不得再调用一次外部回合。
	second, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, nr)
	if err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	if second.ID != first.ID || second.Status != first.Status {
		t.Fatalf("second attempt = %#v, want persisted row %#v", second, first)
	}
	if runner.runCalls != 1 || runner.ensureCalls != 1 {
		t.Fatalf("runner dispatched run=%d ensure=%d, want exactly 1/1", runner.runCalls, runner.ensureCalls)
	}
}

func TestWorkflowNodeAttemptClaimFailureDoesNotDispatch(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-claim-task", "wf-claim-run")
	runner := &scriptedWorkflowNodeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	// 关掉 DB 让 claim 真实失败：任何外部回合都不允许在 claim 提交前发生。
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptRunflowNode(run.ID)); err == nil {
		t.Fatal("attempt on closed store must fail")
	}
	if runner.ensureCalls != 0 || runner.runCalls != 0 {
		t.Fatalf("runner dispatched after claim failure: ensure=%d run=%d", runner.ensureCalls, runner.runCalls)
	}
}

func TestRouterExplicitResumeOfExternalWait(t *testing.T) {
	ctx := context.Background()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	run := f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodePending, "gate-1": RunflowNodeSuccess, "agent-2": RunflowNodeSuccess})
	run.NodeOutputs = map[string]map[string]any{"agent-1": {"outcome": "blocked", "reason": "训练仍在执行"}}
	must(t, f.store.SaveRunflow(ctx, run), "persist wait")
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: run.ID, NodeID: "agent-1", Status: RunflowNodePending, SessionKey: "wf-attempt-session", Output: run.NodeOutputs["agent-1"]})
	runner := &scriptedWorkflowNodeRunner{}
	f.svc.SetWriterGate(NewWriterGate())
	f.svc.SetWorkflowNodeRunner(runner)
	f.agent.calls = []scriptedRouterCall{{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1"}}}
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "训练完成，继续", CommentWorkflowChoiceEmpty, nil)
	must(t, err, "resume")
	waitForCondition(t, func() bool {
		n, err := f.store.RunflowNodeByID(ctx, "nr-1")
		return err == nil && n.Status == RunflowNodeSuccess
	})
	waitRuntimeIdle(t, f.svc, f.root.ID, "task-1")
	rows, err := f.store.ListRunflowNodes(ctx, run.ID)
	must(t, err, "rows")
	resumed, err := f.store.RunflowNodeByID(ctx, "nr-1")
	must(t, err, "resumed row")
	if len(rows) != 3 || resumed.ExecutionGen != 1 || len(runner.execs) != 1 || runner.execs[0].RunflowNode.ID != "nr-1" || runner.execs[0].BoundSessionKey != "wf-attempt-session" {
		t.Fatalf("rows=%d execs=%d", len(rows), len(runner.execs))
	}
}
