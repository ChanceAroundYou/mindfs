package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// 对话回合一开始，任务头就必须离开「待开始」。内置单节点 Workflow（Task 8 后
// 普通留言与「不用 workflow」都走它）同样要在执行端口被唤醒时就投影 running，
// 而不是等第一个节点真正跑起来。
func TestActivityService_BuiltInTurnMarksTaskRunning(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &blockingWorkflowExecutor{started: make(chan struct{}), release: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	_, _, err := f.service.startSelectedExecution(ctx, "task-1", "聊一句", CommentWorkflowChoiceDisabled, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("workflow executor was never invoked")
	}
	waitTaskStatus(t, f.tasks, "task-1", StatusRunning)
	close(exec.release)
}

// workflow 回合在 Router/首个节点启动之前就有一个 running 的占位回复；此时
// 任务也必须已经是 running，不能等第一个节点真正跑起来才投影。
type blockingWorkflowExecutor struct {
	started chan struct{}
	release chan struct{}
}

func (f *blockingWorkflowExecutor) ExecuteActivityWorkflow(_ context.Context, _ Task, _ *WorkflowRun) error {
	close(f.started)
	<-f.release
	return nil
}

func waitTaskStatus(t *testing.T, store *TaskStore, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		task, err := store.GetTask(context.Background(), taskID)
		if err == nil && task.Status == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	task, err := store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	t.Fatalf("task status = %q, want %q", task.Status, want)
}

func waitActivityStatus(t *testing.T, store *ActivityStore, id, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		activity, err := store.Get(context.Background(), id)
		if err == nil && activity.Status == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	activity, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	t.Fatalf("activity status = %q, want %q", activity.Status, want)
}

func TestActivityService_WorkflowTurnMarksTaskRunningBeforeFirstNode(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &blockingWorkflowExecutor{started: make(chan struct{}), release: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	if _, _, err := f.service.startSelectedExecution(ctx, "task-1", "跑一下", CommentWorkflowChoiceEmpty, nil, TurnSelection{}); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("workflow executor was never invoked")
	}
	waitTaskStatus(t, f.tasks, "task-1", StatusRunning)
	close(exec.release)
}

// 投影在「还没有节点开始」时会得到 pending；运行中的任务不能被它降级回
// 「待开始」，否则 Router 决策期间任务头会闪回 pending。
func TestService_ProjectWorkflowTaskStatusKeepsRunningTaskRunning(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "跑一下", CommentWorkflowChoiceEmpty, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	run, err := f.tasks.WorkflowRunByID(ctx, agentAct.RunID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if err := f.tasks.UpdateTaskStatus(ctx, "task-1", StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	svc := NewService(testRoots{root: f.root})
	if err := svc.projectWorkflowTaskStatus(ctx, f.service.tasks, run); err != nil {
		t.Fatalf("projectWorkflowTaskStatus: %v", err)
	}
	waitTaskStatus(t, f.tasks, "task-1", StatusRunning)
}

// 失败的一轮同样要停在待审核。以前失败路径只把任务「恢复原状」，于是回了
// 一条失败原因的卡片落在「待处理」列（现场：任务 #97 的「任务卡卡死」，
// 唯一回复 failed，任务 status=pending，用户以为它从没跑过）。
//
// Task 8 之后普通留言走内置单节点 Workflow：失败投影由运行层负责 —— 节点
// 落 fail 时 projectWorkflowTaskStatus 把任务写成 waiting_user（失败的 Run
// 投影为待审核，等用户接着说话），失败原因经 OnWorkflowRunFailed 留在回复上。
func TestActivityService_FailedBuiltInTurnLandsInWaitingUser(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	_, agentAct, err := f.service.startSelectedExecution(ctx, "task-1", "查一下", CommentWorkflowChoiceDisabled, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	exec.waitExecuted(t)
	run, err := f.tasks.WorkflowRunForTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	node := run.Graph.Nodes[0]

	runtime := NewService(testRoots{root: f.root})
	runtime.SetWriterGate(NewWriterGate())
	runtime.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{errs: []error{errors.New("response stream ended unexpectedly")}})
	nodeRun := NodeRun{ID: "nr-start-1", RunID: run.ID, NodeID: node.ID, Iteration: 1, Attempt: 1, Status: NodeRunQueued}
	if _, err := runtime.RunWorkflowNodeAttempt(ctx, f.tasks, run, node, nodeRun); err == nil {
		t.Fatal("failing node runner must surface the error")
	}
	waitTaskStatus(t, f.tasks, "task-1", StatusWaitingUser)

	if err := f.service.OnWorkflowRunFailed(ctx, run.ID, "response stream ended unexpectedly"); err != nil {
		t.Fatalf("OnWorkflowRunFailed: %v", err)
	}
	waitActivityStatus(t, f.service.activities, agentAct.ID, ActivityStatusFailed)
	activity, err := f.service.activities.Get(ctx, agentAct.ID)
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	if !strings.Contains(activity.Summary, "response stream ended unexpectedly") {
		t.Fatalf("失败原因必须留在回复上，got summary %q", activity.Summary)
	}
}
