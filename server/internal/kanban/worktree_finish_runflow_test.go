package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// 收尾回合的执行载体（Task 9）：BeginFinishWorktree 不再走 directExecutor，而是
// 开一个内置单节点 Runflow，节点经 WorkflowNodeRunner 执行，NodeRun 落库可审计。
// 完成判据不变：节点输出里有 finishTurnDoneMarker 才算收尾成功。

// wireFinishNodeRunner 给 svc 接一个不阻塞、按给定 summary 收尾的节点执行档。
func wireFinishNodeRunner(t *testing.T, svc *Service, summary string) *runtimeRunner {
	t.Helper()
	// blockCall=-1 表示从不阻塞（见 runtimeRunner.RunWorkflowNode 的判据）。
	runner := newRuntimeRunner(-1)
	runner.outcomes = []WorkflowNodeResult{{
		Outcome: WorkflowNodeDone,
		Output:  map[string]any{"summary": summary},
	}}
	svc.SetWorkflowNodeRunner(runner)
	return runner
}

func beginFinish(t *testing.T, svc *Service, rootID, taskID string) {
	t.Helper()
	if _, err := svc.BeginFinishWorktree(context.Background(), BeginFinishInput{RootID: rootID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
}

func finishRunOf(t *testing.T, svc *Service, store *TaskStore, taskID string) *WorkflowRun {
	t.Helper()
	runs, err := store.ListWorkflowRunsForTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListWorkflowRunsForTask: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("期望恰好 1 个 Runflow，实际 %d", len(runs))
	}
	return runs[0]
}

func TestBeginFinishWorktreeRunsFinishTurnThroughBuiltInRunflow(t *testing.T) {
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	wireFinishNodeRunner(t, svc, "收尾完成 "+finishTurnDoneMarker)

	var mu sync.Mutex
	called := false
	svc.SetFinishTurnDone(func(_ string, _ string, _ bool) {
		mu.Lock()
		called = true
		mu.Unlock()
	})

	taskID := mustTaskID(t, svc, root.ID)
	beginFinish(t, svc, root.ID, taskID)

	// 收尾权在结算钩子释放后才还回去：等到令牌不再被持有 = settle 钩子已跑完。
	waitForCondition(t, func() bool { return !svc.Finishing(root.ID, taskID) })
	run := finishRunOf(t, svc, store, taskID)

	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("收尾回合应开内置 Runflow，实际 WorkflowID=%q", run.WorkflowID)
	}
	if prompt := run.Graph.Nodes[0].Params["prompt"]; prompt != finishTurnPromptTemplate {
		t.Fatalf("节点提示词应是收尾模板，实际 %q", prompt)
	}

	// 可审计：NodeRun 落库、成功、输出里带完成标记。
	nodeRuns, err := store.ListWorkflowNodeRuns(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns: %v", err)
	}
	if len(nodeRuns) == 0 {
		t.Fatal("收尾回合没有留下 NodeRun")
	}
	var found bool
	for i := range nodeRuns {
		if nodeRuns[i].Status != NodeRunSuccess {
			continue
		}
		for _, value := range nodeRuns[i].Output {
			if text, ok := value.(string); ok && strings.Contains(text, finishTurnDoneMarker) {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("成功 NodeRun 的输出里没有完成标记")
	}
	task, err := store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q, want waiting_user (收尾成功收口待审核)", task.Status)
	}
	if task.AuxFlags.SessionError != "" {
		t.Fatalf("successful finish must not leave session error: %q", task.AuxFlags.SessionError)
	}

	mu.Lock()
	defer mu.Unlock()
	if !called {
		t.Fatal("收尾成功后没有触发清场回调")
	}
}

func TestBeginFinishWorktreeWithoutDoneMarkerFailsVisibly(t *testing.T) {
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	wireFinishNodeRunner(t, svc, "合并冲突，停下来问人")

	var mu sync.Mutex
	called := false
	svc.SetFinishTurnDone(func(_ string, _ string, _ bool) {
		mu.Lock()
		called = true
		mu.Unlock()
	})

	taskID := mustTaskID(t, svc, root.ID)
	beginFinish(t, svc, root.ID, taskID)

	waitForCondition(t, func() bool { return !svc.Finishing(root.ID, taskID) })

	mu.Lock()
	defer mu.Unlock()
	if called {
		t.Fatal("没有完成标记时不能触发清场回调")
	}
	task, err := store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("收尾失败后任务应回到 waiting_user，实际 %q", task.Status)
	}
	// finish_turn_failed 是 ResumeBlockedWorktreeFinish 的续跑判据：令牌已还，
	// 用户解掉冲突后的下一轮对话能自动补做机械收尾。
	if svc.Finishing(root.ID, taskID) {
		t.Fatal("收尾失败后收尾权没有还回去")
	}
}

// 自动收尾的成功路径与手动路径收口到同一个结算钩子：回调照常触发（api 层落账
// 并清场），收尾权照常还回去；自动专属的落账（finish_auto_failed）只发生在失败
// 路径，由 TestAutoFinishRetriesAfterFailure 钉住。
func TestAutoFinishSuccessRunsThroughCallbackAndReleasesToken(t *testing.T) {
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	wireFinishNodeRunner(t, svc, "收尾完成 "+finishTurnDoneMarker)

	var mu sync.Mutex
	called, succeeded := false, false
	svc.SetFinishTurnDone(func(_ string, _ string, ok bool) {
		mu.Lock()
		called, succeeded = true, ok
		mu.Unlock()
	})

	taskID := mustTaskID(t, svc, root.ID)
	ctx := context.WithValue(context.Background(), autoFinishContextKey{}, true)
	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}

	// 回调在结算钩子里 release 之后异步触发：等回调落地即令牌已还。
	waitForCondition(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return called
	})
	run := finishRunOf(t, svc, store, taskID)
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("自动收尾也应开内置 Runflow，实际 %q", run.WorkflowID)
	}

	mu.Lock()
	defer mu.Unlock()
	if !succeeded {
		t.Fatal("自动收尾成功的回调必须报告成功")
	}
}