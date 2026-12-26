package kanban

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProjectTaskWorkspaceProvision(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	svc, root := newTestService(t, runner)
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root.RootPath}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root.RootPath, "file"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file")
	git("commit", "-m", "init")
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := &projectRunflowActionExecutor{svc: svc, store: store, rootID: root.ID}
	project, err := svc.CreateProjectTask(ctx, CreateTaskInput{RootID: root.ID, Name: "new project task"})
	if err != nil {
		t.Fatal(err)
	}
	readonly := WorkflowDefinition{Nodes: []WorkflowNode{{Kind: NodeKindAgent, Params: map[string]any{"writes_workspace": false}}}}
	write := WorkflowDefinition{Nodes: []WorkflowNode{{Kind: NodeKindAgent}}}
	if err = e.prepareProjectTaskWorkspace(ctx, project.Task.ID, readonly); err != nil {
		t.Fatal(err)
	}
	if runner.worktreeCreateCount != 0 {
		t.Fatal("read-only graph created a worktree")
	}
	if err = e.prepareProjectTaskWorkspace(ctx, project.Task.ID, write); err != nil {
		t.Fatal(err)
	}
	if err = e.prepareProjectTaskWorkspace(ctx, project.Task.ID, write); err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, project.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if runner.worktreeCreateCount != 1 || !task.CreateWorktree || task.WorktreePath == "" {
		t.Fatalf("task=%+v count=%d", task, runner.worktreeCreateCount)
	}
	retained, err := projectTaskRetainWorktree(ctx, store, task.ID)
	if err != nil || !retained {
		t.Fatalf("retain policy: %v %v", retained, err)
	}
	if err := svc.autoMergeTaskWorktreeAfterRun(ctx, store, &Runflow{TaskID: task.ID, IntegrationBranch: taskWorktreeBranchOf(task)}); err != nil {
		t.Fatalf("retained tree attempted merge: %v", err)
	}
	old, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.prepareProjectTaskWorkspace(ctx, old.Task.ID, write); err != nil {
		t.Fatal(err)
	}
	if runner.worktreeCreateCount != 1 {
		t.Fatal("existing task was rebuilt")
	}
}
