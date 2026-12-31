package mindfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestProjectWorkspaceConflictingBindings(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "existing"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateProjectTask(ctx, CreateTaskInput{RootID: root.ID, Name: "candidate"})
	if err != nil {
		t.Fatal(err)
	}
	e := &projectRunflowActionExecutor{svc: svc, store: store, rootID: root.ID}
	if _, err = store.db.ExecContext(ctx, `UPDATE tasks SET status='running' WHERE id=?`, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{Kind: NodeKindAgent}}}
	if err = e.preflightProjectTaskWorkspace(ctx, second.Task.ID, graph); err == nil || !strings.Contains(err.Error(), first.Task.ID) {
		t.Fatalf("missing root preflight conflict: %v", err)
	}
	if err = e.prepareProjectTaskWorkspace(ctx, second.Task.ID, graph); err == nil || !strings.Contains(err.Error(), first.Task.ID) {
		t.Fatalf("missing root conflict: %v", err)
	}
	concurrent := make(chan error, 4)
	for i := 0; i < cap(concurrent); i++ {
		go func() { concurrent <- e.preflightProjectTaskWorkspace(ctx, second.Task.ID, graph) }()
	}
	for i := 0; i < cap(concurrent); i++ {
		if got := <-concurrent; got == nil || !strings.Contains(got.Error(), first.Task.ID) {
			t.Fatalf("concurrent preflight missed blocker: %v", got)
		}
	}
	if err = e.prepareProjectTaskWorkspace(ctx, second.Task.ID, WorkflowDefinition{Nodes: []WorkflowNode{{Kind: NodeKindAgent, Params: map[string]any{"writes_workspace": false}}}}); err != nil {
		t.Fatalf("readonly blocked: %v", err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE tasks SET status='pending' WHERE id=?`, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err = os.Symlink(tree, alias); err != nil {
		t.Fatal(err)
	}
	if err = store.setWorktreeRefs(ctx, first.Task.ID, root.ID, tree, true); err != nil {
		t.Fatal(err)
	}
	if err = store.setWorktreeRefs(ctx, second.Task.ID, root.ID, alias, true); err != nil {
		t.Fatal(err)
	}
	if err = e.prepareProjectTaskWorkspace(ctx, second.Task.ID, graph); err == nil || !strings.Contains(err.Error(), first.Task.ID) {
		t.Fatalf("missing duplicate tree conflict: %v", err)
	}
	child := filepath.Join(tree, "child")
	if err = os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err = store.setWorktreeRefs(ctx, second.Task.ID, root.ID, child, true); err != nil {
		t.Fatal(err)
	}
	if err = e.preflightProjectTaskWorkspace(ctx, second.Task.ID, graph); err == nil || !strings.Contains(err.Error(), first.Task.ID) {
		t.Fatalf("missing nested tree conflict: %v", err)
	}
	if err = store.setWorktreeRefs(ctx, first.Task.ID, root.ID, child, true); err != nil {
		t.Fatal(err)
	}
	if err = store.setWorktreeRefs(ctx, second.Task.ID, root.ID, tree, true); err != nil {
		t.Fatal(err)
	}
	if err = e.preflightProjectTaskWorkspace(ctx, second.Task.ID, graph); err == nil || !strings.Contains(err.Error(), first.Task.ID) {
		t.Fatalf("missing ancestor tree conflict: %v", err)
	}
	independent := t.TempDir()
	if err = store.setWorktreeRefs(ctx, second.Task.ID, root.ID, independent, true); err != nil {
		t.Fatal(err)
	}
	if err = e.preflightProjectTaskWorkspace(ctx, second.Task.ID, graph); err != nil {
		t.Fatalf("independent tree blocked: %v", err)
	}
}
