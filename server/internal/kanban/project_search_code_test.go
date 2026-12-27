package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectCodeInspection(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("input.go", "first\nproject_tasks\nlast\nproject_tasks\n")
	write("secret.go", "project_tasks")
	write("ignored.txt", "project_tasks")
	if err := os.Symlink(filepath.Join(dir, "input.go"), filepath.Join(dir, "b.go")); err != nil {
		t.Log("no symlink support")
	}
	target := &routerReadTarget{root: dir}
	env := routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return target, nil }}
	call := func(tool RouterToolSpec, args string) string {
		t.Helper()
		out, err := tool.Handler(t.Context(), []byte(args))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	search := env.projectSearchCode()
	a := call(search, `{"query":"project_tasks","glob":"*.go","limit":1,"context_lines":1}`)
	if !strings.Contains(a, `"next_offset":1`) || !strings.Contains(a, `"line":2`) || !strings.Contains(a, `first\nproject_tasks\nlast`) {
		t.Fatal(a)
	}
	b := call(search, `{"query":"project_tasks","glob":"*.go","offset":1}`)
	if strings.Contains(b, "secret.go") || strings.Contains(b, "ignored.txt") || strings.Contains(b, "b.go") || !strings.Contains(b, `"line":4`) {
		t.Fatal(b)
	}
	for _, arg := range []string{`{"path":"..","query":"x"}`, `{"path":"secret.go","query":"x"}`, `{"query":"x","limit":500}`} {
		if _, err := search.Handler(t.Context(), []byte(arg)); err == nil {
			t.Fatalf("accepted %s", arg)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "input.go", "secret.go")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "sample")
	sha := git("rev-parse", "HEAD")
	write("input.go", "second version\n")
	inspect := env.projectGitInspect()
	for _, arg := range []string{`{}`, `{"commit":"` + sha + `"}`, `{"history":true}`} {
		out := call(inspect, arg)
		if !strings.Contains(out, sha) || strings.Contains(out, "secret.go") || (!strings.Contains(arg, "history") && !strings.Contains(out, "input.go")) {
			t.Fatal(out)
		}
	}
	if _, err := inspect.Handler(context.Background(), json.RawMessage(`{"commit":"--all"}`)); err == nil {
		t.Fatal("flag as commit")
	}
}

func TestProjectObservedWorker(t *testing.T) {
	ctx := t.Context()
	f := newCompletionFixture(t, nil)
	f.addAttempt(t, "build", RunflowNodeFail, nil, "")
	if _, err := f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET session_key='bound' WHERE run_id=?`, f.run.ID); err != nil {
		t.Fatal(err)
	}
	run, key, err := projectWorkerBinding(ctx, f.store, f.task.ID, f.run.ID+"-build")
	if err != nil || run != f.run.ID || key != "bound" {
		t.Fatalf("binding: %q %q %v", run, key, err)
	}
	if _, _, err = projectWorkerBinding(ctx, f.store, f.task.ID, "other-attempt"); err == nil {
		t.Fatal("unrelated attempt accepted")
	}
}

// Exercise a real retained checkout without creating, moving or editing it.
func TestProjectRegisteredWorktree(t *testing.T) {
	dir := os.Getenv("MINDFS_TEST_PROJECT_REPO")
	rel := os.Getenv("MINDFS_TEST_PROJECT_TREE")
	if dir == "" || rel == "" {
		t.Skip("requires a persistent Git checkout fixture")
	}
	ctx := t.Context()
	fixture := newCompletionFixture(t, nil)
	path := filepath.Join(dir, rel)
	cmd := exec.Command("git", "branch", "--show-current")
	cmd.Dir = path
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	branch := strings.TrimSpace(string(b))
	if _, err = fixture.store.db.ExecContext(ctx, "UPDATE tasks SET worktree_path=?,worktree_branch=? WHERE id=?", path, branch, fixture.task.ID); err != nil {
		t.Fatal(err)
	}
	root := &routerReadTarget{root: dir, auth: RouterReadAuthorization{RootID: fixture.store.root.ID, RootPath: dir}}
	target, err := projectWorktreeTarget(ctx, fixture.store, root, fixture.task.ID, "")
	if err != nil || target.root != path {
		t.Fatalf("selected wrong tree: %v %v", target, err)
	}
	scoped := routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return target, nil }}
	out, err := scoped.projectGitInspect().Handler(ctx, []byte("{}"))
	if err != nil || !strings.Contains(out, branch) {
		t.Fatalf("inspect: %v %s", err, out)
	}
	out, err = scoped.readFileTool().Handler(ctx, []byte(`{"path":"go.mod"}`))
	if err != nil || !strings.Contains(out, "module mindfs") {
		t.Fatalf("read: %v", err)
	}
	if _, err = fixture.store.db.ExecContext(ctx, "UPDATE tasks SET worktree_branch='different' WHERE id=?", fixture.task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = projectWorktreeTarget(ctx, fixture.store, root, fixture.task.ID, ""); err == nil {
		t.Fatal("stale branch accepted")
	}
}

func TestProjectWorkerHistoryStaysOnOriginalTask(t *testing.T) {
	f := newCompletionFixture(t, nil)
	f.addAttempt(t, "build", RunflowNodeFail, nil, "")
	ctx := t.Context()
	_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET session_key='old-key' WHERE run_id=?", f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.db.ExecContext(ctx, "DELETE FROM task_execution_engines WHERE task_id=?", f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, key, err := projectWorkerBinding(ctx, f.store, f.task.ID, f.run.ID+"-build")
	if err != nil || run != f.run.ID || key != "old-key" {
		t.Fatalf("old binding %q %q %v", run, key, err)
	}
	if _, _, err = projectWorkerBinding(ctx, f.store, "different", f.run.ID+"-build"); err == nil {
		t.Fatal("accepted another task")
	}
}
