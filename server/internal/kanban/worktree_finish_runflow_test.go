package kanban

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// finishTurnRunner 是新直接收尾路径的测试替身：会话绑定按真实适配器的约束
// 校验（必须已有会话键且原样返回），成功时按 Git 事实合并分支。
type finishTurnRunner struct {
	mu        sync.Mutex
	runCalls  int
	execs     []WorkflowNodeExecution
	started   chan struct{}
	startOnce sync.Once
	release   chan struct{}

	blockCall   int
	mergeOnRun  bool
	outcomes    []WorkflowNodeResult
	errs        []error
	ensureError error
}

func newFinishTurnRunner(blockCall int) *finishTurnRunner {
	return &finishTurnRunner{blockCall: blockCall, started: make(chan struct{})}
}

func (r *finishTurnRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	if r.ensureError != nil {
		return "", r.ensureError
	}
	key := strings.TrimSpace(exec.BoundSessionKey)
	if key == "" {
		return "", errors.New("finish runner requires an existing bound session")
	}
	return key, nil
}

func (r *finishTurnRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	idx := r.runCalls
	r.runCalls++
	r.execs = append(r.execs, exec)
	r.mu.Unlock()
	r.startOnce.Do(func() { close(r.started) })
	if r.blockCall == idx && r.release != nil {
		select {
		case <-r.release:
		case <-ctx.Done():
			return WorkflowNodeResult{}, ctx.Err()
		}
	}
	if idx < len(r.errs) && r.errs[idx] != nil {
		return WorkflowNodeResult{}, r.errs[idx]
	}
	if r.mergeOnRun && strings.TrimSpace(exec.RuntimeRootPath) != "" {
		if err := mergeBranchForTest(exec.RuntimeRootPath, exec.Task.WorktreeBranch); err != nil {
			return WorkflowNodeResult{}, err
		}
	}
	if idx < len(r.outcomes) {
		return r.outcomes[idx], nil
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
}

func (r *finishTurnRunner) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runCalls
}

func (r *finishTurnRunner) promptOf(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i < 0 || i >= len(r.execs) {
		return ""
	}
	return r.execs[i].Prompt
}

func wireFinishNodeRunner(t *testing.T, svc *Service, _ string) *finishTurnRunner {
	t.Helper()
	runner := newFinishTurnRunner(-1)
	runner.mergeOnRun = true
	svc.SetWorkflowNodeRunner(runner)
	return runner
}

func waitFinishTurnStarted(t *testing.T, runner *finishTurnRunner) {
	t.Helper()
	select {
	case <-runner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for finish turn runner to start")
	}
}

func TestBeginFinishWorktreeRunsDirectFinishTurnWithoutRunflow(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	parkAtWaitingUser(t, svc, root.ID, taskID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	runner := newFinishTurnRunner(-1)
	runner.mergeOnRun = true
	svc.SetWorkflowNodeRunner(runner)

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	waitFinishIdle(t, svc, root.ID, taskID)

	if calls := runner.calls(); calls != 1 {
		t.Fatalf("finish runner calls = %d, want 1 direct turn", calls)
	}
	if !strings.Contains(runner.promptOf(0), "worktree 收尾") {
		t.Fatalf("finish prompt = %q, want worktree finish prompt", runner.promptOf(0))
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	runs, err := store.ListWorkflowRunsForTask(ctx, taskID)
	if err != nil {
		t.Fatalf("ListWorkflowRunsForTask: %v", err)
	}
	if len(runs) != 0 {
		t.Fatalf("direct finish created %d workflow runs, want none", len(runs))
	}
	got := mustGetTask(t, svc, root.ID, taskID)
	if got.AuxFlags.SessionError != "" {
		t.Fatalf("successful direct finish left session error: %q", got.AuxFlags.SessionError)
	}
}

func TestBeginFinishWorktreeFailsExplicitlyWhenGitFactsRemain(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	parkAtWaitingUser(t, svc, root.ID, taskID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	runner := newFinishTurnRunner(-1)
	runner.outcomes = []WorkflowNodeResult{{
		Outcome: WorkflowNodeDone,
		Output:  map[string]any{"summary": "done\n" + finishTurnDoneMarker},
	}}
	svc.SetWorkflowNodeRunner(runner)

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	waitFinishIdle(t, svc, root.ID, taskID)

	task := mustGetTask(t, svc, root.ID, taskID)
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q, want waiting_user", task.Status)
	}
	if strings.TrimSpace(task.AuxFlags.SessionError) == "" {
		t.Fatal("finish claimed done without Git facts, want visible failure")
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if latest := latestFinishEvent(t, store, taskID); latest != "finish_turn_failed" {
		t.Fatalf("latest finish event = %q, want finish_turn_failed", latest)
	}
}

func TestAutoFinishSuccessRunsThroughCallbackAndReleasesToken(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	parkAtWaitingUser(t, svc, root.ID, taskID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	runner := newFinishTurnRunner(-1)
	runner.mergeOnRun = true
	svc.SetWorkflowNodeRunner(runner)

	var mu sync.Mutex
	var succeeded bool
	called := make(chan struct{})
	svc.SetFinishTurnDone(func(_, _ string, ok bool) {
		mu.Lock()
		succeeded = ok
		mu.Unlock()
		close(called)
	})

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for finish callback")
	}
	waitFinishIdle(t, svc, root.ID, taskID)
	mu.Lock()
	defer mu.Unlock()
	if !succeeded {
		t.Fatal("自动收尾成功的回调必须报告成功")
	}
}
