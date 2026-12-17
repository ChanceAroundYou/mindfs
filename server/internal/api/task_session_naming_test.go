package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func tempDirForSessionNaming(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func mkdirAllForSessionNaming(path string) error {
	return os.MkdirAll(path, 0o755)
}

func setupSessionNamingApp(t *testing.T) (*AppContext, *kanban.Service, fs.RootInfo) {
	t.Helper()
	parent := tempDirForSessionNaming(t)
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert returned error: %v", err)
	}
	app := &AppContext{Dirs: registry, Prober: testProberWithAgents("claude")}
	svc := kanban.NewService(app)
	app.Kanban = svc
	return app, svc, root
}

// builtinNodeExec 构造内置单节点 Workflow 的节点执行档：普通留言与「不用
// workflow」都从它开 Runflow，任务主会话由它的第一个可运行节点建立。
func builtinNodeExec(rootID string, task kanban.Task) kanban.WorkflowNodeExecution {
	return kanban.WorkflowNodeExecution{
		RootID: rootID,
		Task:   task,
		Node:   kanban.BuiltinWorkflowDefinition().Nodes[0],
	}
}

// 任务主会话名带任务名与「 / #编号」后缀（内置节点名再缀在后面区分轮次）。
func TestEnsureWorkflowNodeSessionNamesSessionAfterTaskName(t *testing.T) {
	app, svc, root := setupSessionNamingApp(t)
	ctx := context.Background()
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, Name: "登录页闪退"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	key, err := app.EnsureWorkflowNodeSession(ctx, builtinNodeExec(root.ID, detail.Task))
	if err != nil {
		t.Fatalf("EnsureWorkflowNodeSession: %v", err)
	}
	want := fmt.Sprintf("登录页闪退 / #%d · 普通对话", detail.Task.TaskNumber)
	if got := sessionNameForTest(t, app, root.ID, key); got != want {
		t.Fatalf("session name = %q, want %q", got, want)
	}
}

func TestEnsureWorkflowNodeSessionFallsBackToTaskNumber(t *testing.T) {
	app, svc, root := setupSessionNamingApp(t)
	ctx := context.Background()
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	key, err := app.EnsureWorkflowNodeSession(ctx, builtinNodeExec(root.ID, detail.Task))
	if err != nil {
		t.Fatalf("EnsureWorkflowNodeSession: %v", err)
	}
	want := fmt.Sprintf("#%d · 普通对话", detail.Task.TaskNumber)
	if got := sessionNameForTest(t, app, root.ID, key); got != want {
		t.Fatalf("session name = %q, want %q", got, want)
	}
}

// 任务改名同步到会话时后缀必须还在：bindTaskSessionNames 拿的是调用方传进来的
// 任务名，改名一次就把建会话时拼上的 " / #编号" 抹掉了。
func TestBindTaskSessionNamesKeepsNumberSuffix(t *testing.T) {
	app, svc, root := setupSessionNamingApp(t)
	ctx := context.Background()
	created, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, Name: "旧名"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if created.Task.TaskNumber <= 0 {
		t.Fatalf("task_number = %d, want a positive number to build the suffix from", created.Task.TaskNumber)
	}
	key, err := app.EnsureWorkflowNodeSession(ctx, builtinNodeExec(root.ID, created.Task))
	if err != nil {
		t.Fatalf("EnsureWorkflowNodeSession: %v", err)
	}
	renamed, err := svc.RenameTask(ctx, root.ID, created.Task.ID, "新名")
	if err != nil {
		t.Fatalf("RenameTask: %v", err)
	}
	renamed.Task.MainSessionKey = key

	want := kanban.TaskSessionName("新名", created.Task.TaskNumber)
	h := &HTTPHandler{AppContext: app}
	h.bindTaskSessionNames(ctx, root.ID, renamed)

	if got := sessionNameForTest(t, app, root.ID, key); got != want {
		t.Fatalf("session name after task rename = %q, want %q", got, want)
	}
	// 再同步一次不能叠成 "新名 / #8 / #8"。
	h.bindTaskSessionNames(ctx, root.ID, renamed)
	if got := sessionNameForTest(t, app, root.ID, key); got != want {
		t.Fatalf("session name after second sync = %q, want %q (no accumulation)", got, want)
	}
}

func sessionNameForTest(t *testing.T, app *AppContext, rootID, key string) string {
	t.Helper()
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("GetSessionManager returned error: %v", err)
	}
	sess, err := manager.Get(context.Background(), key, 0)
	if err != nil {
		t.Fatalf("manager.Get returned error: %v", err)
	}
	return sess.Name
}
