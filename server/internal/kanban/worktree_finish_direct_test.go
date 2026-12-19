package kanban

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// directFinishRunner 是可观察的收尾执行档：收尾不再落 WorkflowRun / NodeRun，
// 服务直接经既有节点端口复用会话。
type directFinishRunner struct {
	mu      sync.Mutex
	ensure  int
	runs    int
	execs   []WorkflowNodeExecution
	onRun   func(context.Context, WorkflowNodeExecution) (WorkflowNodeResult, error)
	onCheck func(context.Context, WorkflowNodeExecution) (string, error)
}

func (r *directFinishRunner) EnsureWorkflowNodeSession(ctx context.Context, exec WorkflowNodeExecution) (string, error) {
	r.mu.Lock()
	r.ensure++
	r.execs = append(r.execs, exec)
	r.mu.Unlock()
	if r.onCheck != nil {
		return r.onCheck(ctx, exec)
	}
	if strings.TrimSpace(exec.BoundSessionKey) == "" {
		return "", errors.New("bound session key required")
	}
	return exec.BoundSessionKey, nil
}

func (r *directFinishRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	r.runs++
	r.execs = append(r.execs, exec)
	r.mu.Unlock()
	if r.onRun != nil {
		return r.onRun(ctx, exec)
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
}

func (r *directFinishRunner) snapshot() (ensure, runs int, execs []WorkflowNodeExecution) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensure, r.runs, append([]WorkflowNodeExecution(nil), r.execs...)
}

func mergeBranchForTest(worktreePath, branch string) error {
	cmd := osexec.Command("git", "-C", worktreePath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("resolve common dir: %w: %s", err, out)
	}
	common := strings.TrimSpace(string(out))
	mainDir := filepath.Dir(common)
	if branch == "" {
		branch = "task-1"
	}
	merge := osexec.Command("git", "-C", mainDir, "merge", "--no-edit", branch)
	if out, err := merge.CombinedOutput(); err != nil {
		return fmt.Errorf("merge %s: %w: %s", branch, err, out)
	}
	return nil
}

func waitFinishIdle(t *testing.T, svc *Service, rootID, taskID string) {
	t.Helper()
	waitForCondition(t, func() bool { return !svc.Finishing(rootID, taskID) })
}

func TestBeginFinishWorktreeReusesSessionWithoutNewRunflowOrNodeRun(t *testing.T) {
	ctx := context.Background()
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}

	runner := &directFinishRunner{}
	runner.onRun = func(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
		if err := mergeBranchForTest(exec.RuntimeRootPath, exec.Task.WorktreeBranch); err != nil {
			return WorkflowNodeResult{}, err
		}
		return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "收尾完成"}}, nil
	}
	svc.SetWorkflowNodeRunner(runner)

	done := make(chan bool, 1)
	svc.SetFinishTurnDone(func(_, _ string, ok bool) { done <- ok })

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("收尾完成后回调必须报告成功")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for finish callback")
	}
	waitFinishIdle(t, svc, root.ID, taskID)

	ensure, runs, execs := runner.snapshot()
	if ensure == 0 || runs != 1 {
		t.Fatalf("runner ensure=%d runs=%d, want session reuse and one finish turn", ensure, runs)
	}
	var runExec WorkflowNodeExecution
	for _, exec := range execs {
		if exec.Prompt != "" {
			runExec = exec
		}
	}
	if runExec.BoundSessionKey != "sess-main" || runExec.NodeRun.SessionKey != "sess-main" {
		t.Fatalf("finish session binding = %#v, want existing main session", runExec)
	}
	if runExec.NodeRun.ID != "" {
		t.Fatalf("direct finish must not allocate a NodeRun row, got id=%q", runExec.NodeRun.ID)
	}
	if runExec.RuntimeRootPath != worktreePath {
		t.Fatalf("runtime root = %q, want worktree %q", runExec.RuntimeRootPath, worktreePath)
	}
	if strings.Contains(runExec.Prompt, finishTurnDoneMarker) {
		t.Fatalf("finish prompt still requires a text marker: %q", runExec.Prompt)
	}
	workflowRuns, err := store.ListWorkflowRunsForTask(ctx, taskID)
	if err != nil {
		t.Fatalf("ListWorkflowRunsForTask: %v", err)
	}
	if len(workflowRuns) != 0 {
		t.Fatalf("direct finish must not create Runflow rows, got %#v", workflowRuns)
	}
}

func TestBeginFinishWorktreeUsesLatestNodeSessionAndRejectsMissingSession(t *testing.T) {
	ctx := context.Background()
	t.Run("latest node session wins", func(t *testing.T) {
		svc, root, _, _ := finishFixture(t, "from worktree\n")
		taskID := mustTaskID(t, svc, root.ID)
		if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
			t.Fatalf("SetTaskMainSessionKey: %v", err)
		}
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		run := &WorkflowRun{ID: "run-worker", TaskID: taskID, Revision: 1, Graph: builtinWorkflowGraph(TurnSelection{}, "build")}
		if err := store.CreateWorkflowRunAndSetEngine(ctx, run); err != nil {
			t.Fatalf("CreateWorkflowRunAndSetEngine: %v", err)
		}
		startWorkflowAgentNode(t, store, run.ID, run.Graph.Nodes[0].ID, "sess-node")

		runner := &directFinishRunner{}
		runner.onRun = func(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
			if err := mergeBranchForTest(exec.RuntimeRootPath, exec.Task.WorktreeBranch); err != nil {
				return WorkflowNodeResult{}, err
			}
			return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
		}
		svc.SetWorkflowNodeRunner(runner)
		done := make(chan bool, 1)
		svc.SetFinishTurnDone(func(_, _ string, ok bool) { done <- ok })

		if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
			t.Fatalf("BeginFinishWorktree: %v", err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for finish callback")
		}
		_, runs, execs := runner.snapshot()
		if runs != 1 {
			t.Fatalf("runs=%d, want 1", runs)
		}
		for _, exec := range execs {
			if exec.Prompt != "" && exec.BoundSessionKey != "sess-node" {
				t.Fatalf("BoundSessionKey=%q, want latest workflow node session sess-node", exec.BoundSessionKey)
			}
		}
	})

	t.Run("no session fails explicitly without creating one", func(t *testing.T) {
		svc, root, _, _ := finishFixture(t, "from worktree\n")
		taskID := mustTaskID(t, svc, root.ID)
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		runner := &directFinishRunner{}
		svc.SetWorkflowNodeRunner(runner)
		_, err = svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID})
		if err == nil {
			t.Fatal("BeginFinishWorktree without any reusable session must fail explicitly")
		}
		if !strings.Contains(err.Error(), "会话") {
			t.Fatalf("error = %v, want explicit session message", err)
		}
		_, runs, _ := runner.snapshot()
		if runs != 0 {
			t.Fatalf("runner must not start without a session, runs=%d", runs)
		}
		runsList, err := store.ListWorkflowRunsForTask(ctx, taskID)
		if err != nil {
			t.Fatalf("ListWorkflowRunsForTask: %v", err)
		}
		if len(runsList) != 0 {
			t.Fatalf("no Runflow may be created, got %#v", runsList)
		}
	})
}

func TestBeginFinishWorktreeRecoversFromRunnerErrorByGitFacts(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	runner := &directFinishRunner{}
	runner.onRun = func(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
		if err := mergeBranchForTest(exec.RuntimeRootPath, exec.Task.WorktreeBranch); err != nil {
			return WorkflowNodeResult{}, err
		}
		// API 502 会丢掉文本回复：判定只看 Git 事实，不能因此判失败。
		return WorkflowNodeResult{}, errors.New("502 bad gateway")
	}
	svc.SetWorkflowNodeRunner(runner)
	done := make(chan bool, 1)
	svc.SetFinishTurnDone(func(_, _ string, ok bool) { done <- ok })

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("Git facts already merged: callback must report success despite runner error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for finish callback")
	}
	waitFinishIdle(t, svc, root.ID, taskID)
}

func TestBeginFinishWorktreeRejectsClaimedDoneWithoutGitFacts(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	runner := &directFinishRunner{}
	runner.onRun = func(_ context.Context, _ WorkflowNodeExecution) (WorkflowNodeResult, error) {
		return WorkflowNodeResult{Outcome: WorkflowNodeDone}, nil
	}
	svc.SetWorkflowNodeRunner(runner)
	var called bool
	svc.SetFinishTurnDone(func(_, _ string, _ bool) { called = true })

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	waitFinishIdle(t, svc, root.ID, taskID)
	waitForCondition(t, func() bool {
		events, _ := store.ListEvents(ctx, taskID)
		for _, event := range events {
			if event.Type == "finish_turn_failed" {
				return true
			}
		}
		return false
	})
	if called {
		t.Fatal("runner claiming done without merged Git facts must not trigger finish success callback")
	}
}

func TestBeginFinishWorktreePreservesTerminalTaskOnFailure(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if _, err := svc.setTaskStatus(ctx, root.ID, taskID, StatusSuccess, "task_completed", "", true); err != nil {
		t.Fatalf("setTaskStatus: %v", err)
	}
	before, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask before: %v", err)
	}
	runner := &directFinishRunner{}
	runner.onRun = func(_ context.Context, _ WorkflowNodeExecution) (WorkflowNodeResult, error) {
		return WorkflowNodeResult{}, errors.New("recording degraded: disk full")
	}
	svc.SetWorkflowNodeRunner(runner)
	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	waitFinishIdle(t, svc, root.ID, taskID)
	waitForCondition(t, func() bool {
		events, _ := store.ListEvents(ctx, taskID)
		for _, event := range events {
			if event.Type == "finish_turn_failed" {
				return true
			}
		}
		return false
	})
	after, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask after: %v", err)
	}
	if after.Status != StatusSuccess || after.CompletedAt != before.CompletedAt {
		t.Fatalf("terminal task altered by finish failure: status %q→%q completed %q→%q",
			before.Status, after.Status, before.CompletedAt, after.CompletedAt)
	}
}

func TestFinishTaskWorktreeUsesRegistryPathAndClosesEntry(t *testing.T) {
	ctx := context.Background()
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if err := store.ClearWorktreeRefs(ctx, taskID); err != nil {
		t.Fatalf("ClearWorktreeRefs: %v", err)
	}
	entry, err := store.UpsertWorktreeEntry(ctx, WorktreeEntry{
		TaskID: taskID, WorktreeID: "w-registry", Branch: task.WorktreeBranch,
		Path: worktreePath, RootID: root.ID, State: WorktreeStateActive,
	})
	if err != nil {
		t.Fatalf("UpsertWorktreeEntry: %v", err)
	}
	if _, err := svc.FinishTaskWorktree(ctx, FinishWorktreeInput{
		RootID: root.ID, TaskID: taskID, DeleteBranch: true, PruneOrphans: true,
	}); err != nil {
		t.Fatalf("FinishTaskWorktree using registry path: %v", err)
	}
	closed, err := store.GetWorktreeEntry(ctx, taskID, entry.WorktreeID)
	if err != nil {
		t.Fatalf("GetWorktreeEntry: %v", err)
	}
	if closed.State != WorktreeStateClosed {
		t.Fatalf("registry state = %q, want closed", closed.State)
	}
	if _, err := os.Stat(worktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree path still exists after finish: stat err=%v", err)
	}
	if _, err := svc.FinishTaskWorktree(ctx, FinishWorktreeInput{RootID: root.ID, TaskID: taskID}); !errors.Is(err, ErrWorktreeAbsent) {
		t.Fatalf("repeat finish err = %v, want ErrWorktreeAbsent idempotent", err)
	}
}

func TestAutoFinishInfrastructureFailurePreservesTerminalTask(t *testing.T) {
	ctx := context.Background()
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	// 故意不写 main_session_key：自动收尾会在启动回合时因 E06 明确失败。
	svc.SetWorkflowNodeRunner(newFinishTurnRunner(-1))
	svc.SetSessionRunningProbe(func(string) bool { return false })
	svc.SetAutoFinishEnabled(true)
	if _, err := svc.setTaskStatus(ctx, root.ID, taskID, StatusSuccess, "task_completed", "", true); err != nil {
		t.Fatalf("setTaskStatus success: %v", err)
	}
	before, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask before: %v", err)
	}
	if before.CompletedAt == "" {
		t.Fatal("success fixture must carry completed_at")
	}
	waitForCondition(t, func() bool {
		task, err := store.GetTask(ctx, taskID)
		return err == nil && strings.TrimSpace(task.AuxFlags.SessionError) != ""
	})
	after, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask after: %v", err)
	}
	if after.Status != StatusSuccess || after.CompletedAt != before.CompletedAt {
		t.Fatalf("auto-finish infrastructure failure altered terminal task: status %q→%q completed %q→%q",
			before.Status, after.Status, before.CompletedAt, after.CompletedAt)
	}
	if strings.TrimSpace(after.AuxFlags.SessionError) == "" {
		t.Fatal("auto-finish failure must remain visible in session_error")
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("auto-finish failure must leave worktree locatable: %v", err)
	}
}
