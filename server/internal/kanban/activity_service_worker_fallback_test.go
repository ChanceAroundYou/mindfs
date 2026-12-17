package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 运行节点（worker）没有工作流库：`/api/workflows` 属于控制面（worker 上 403），
// deploy 只推二进制与 agents.json，worker 的 <config-dir>/workflows.json 永远不
// 存在。内置单节点 Workflow 的定义是代码拥有的，不依赖目录：worker 上「empty →
// 自动选择」回落到内置 Runflow，节点照常能回答与干活，而不是 13ms 内落 failed。
//
// Task 8 之后没有直连降级：回落的目标就是内置 workflow，执行端口缺失时显式失败。
func TestActivityService_NoWorkflowsFallsBackToBuiltInWorkflow(t *testing.T) {
	ctx := context.Background()
	f := setupWorkflowlessActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)
	direct := &fakeDirectExecutor{reply: "不该出现的降级回复", done: make(chan struct{})}
	f.service.SetDirectExecutor(direct)

	_, agentAct, err := f.service.CreateUserActivity(ctx, "task-1", "你好", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	exec.waitExecuted(t)
	select {
	case <-direct.done:
		t.Fatal("direct executor must not run: built-in workflow replaces direct fallback")
	case <-time.After(50 * time.Millisecond):
	}
	if agentAct.RunID == "" {
		t.Fatal("fallback must link the agent activity to the built-in runflow")
	}
	run, err := f.tasks.WorkflowRunForTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
}

// 显式指定 workflow 的留言在无工作流库的节点上必须可见地失败（版本不存在），
// 不能降级直连。只有 empty（自动选择）才允许在没有工作流库时降级。
func TestActivityService_NoWorkflowsFailsForSpecifiedChoice(t *testing.T) {
	ctx := context.Background()
	f := setupWorkflowlessActivityService(t)
	direct := &fakeDirectExecutor{reply: "不该出现的降级回复", done: make(chan struct{})}
	f.service.SetDirectExecutor(direct)
	version := "workflow-from-control-plane@r1"

	_, agentAct, err := f.service.CreateUserActivity(ctx, "task-1", "继续", CommentWorkflowChoiceSpecified, &version)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	stored := waitFinishedActivity(t, f.service, agentAct.ID, ActivityStatusFailed)
	if stored.Summary != ErrVersionNotFound.Error() {
		t.Fatalf("summary = %q, want %q", stored.Summary, ErrVersionNotFound.Error())
	}
	select {
	case <-direct.done:
		t.Fatal("direct executor must not run when a specified version is missing")
	case <-time.After(50 * time.Millisecond):
	}
}

// 没有 workflow 执行端口时必须显式失败：不能把「没人能执行」伪装成成功，
// 也不能留下永久 pending，更不能退回直连（Task 8 移除了直连回落）。
func TestActivityService_NoWorkflowsWithoutExecutorFails(t *testing.T) {
	ctx := context.Background()
	f := setupWorkflowlessActivityService(t)

	_, agentAct, err := f.service.CreateUserActivity(ctx, "task-1", "你好", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	stored := waitFinishedActivity(t, f.service, agentAct.ID, ActivityStatusFailed)
	if !strings.Contains(stored.Summary, "executor") {
		t.Fatalf("summary = %q, want an executor diagnosis", stored.Summary)
	}
}

type workflowlessFixture struct {
	service *ActivityService
	tasks   *TaskStore
}

func setupWorkflowlessActivityService(t *testing.T) *workflowlessFixture {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	tasks, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = tasks.Close() })
	if _, err := tasks.CreateTask(ctx,
		Task{ID: "task-1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "event-1", TaskID: "task-1", Type: "created"},
	); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	workflows := newWorkflowStore(t.TempDir()) // 空库，等价于 worker 上没有 workflows.json
	svc := NewActivityService(tasks, workflows, NewWorkflowRecommender(workflows, nil))
	return &workflowlessFixture{service: svc, tasks: tasks}
}

func waitFinishedActivity(t *testing.T, svc *ActivityService, activityID, want string) *TaskActivity {
	t.Helper()
	ctx := context.Background()
	var stored *TaskActivity
	var err error
	for i := 0; i < 100; i++ {
		stored, err = svc.activities.Get(ctx, activityID)
		if err == nil && stored.Status == want {
			return stored
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Get(%s): %v", activityID, err)
	}
	t.Fatalf("activity status = %q, want %q", stored.Status, want)
	return nil
}
