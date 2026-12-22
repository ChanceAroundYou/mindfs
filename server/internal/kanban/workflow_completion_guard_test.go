package kanban

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluateCompletionRejectsOpenNecessaryNode(t *testing.T) {
	f := newCompletionFixture(t, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "done"}, "")
	f.run.Graph.Nodes = append(f.run.Graph.Nodes, wfNode("review", NodeKindAgent))
	must(t, f.store.SaveRunflow(context.Background(), f.run), "SaveRunflow")

	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("report passed while review node is still open: %+v", report)
	}
	item := completionItem(t, report, "necessary_nodes_ready")
	if item.Pass || !strings.Contains(item.Detail, "review") {
		t.Fatalf("necessary_nodes_ready = %+v, want failure naming review", item)
	}
}

func TestEvaluateCompletionRejectsFailedNecessaryNode(t *testing.T) {
	f := newCompletionFixture(t, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "done"}, "")
	f.run.Graph.Nodes = append(f.run.Graph.Nodes, wfNode("review", NodeKindAgent))
	must(t, f.store.SaveRunflow(context.Background(), f.run), "SaveRunflow")
	f.addAttempt(t, "review", RunflowNodeFail, map[string]any{"summary": "rejected"}, "")

	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("report passed while review failed: %+v", report)
	}
	item := completionItem(t, report, "necessary_nodes_ready")
	if item.Pass || !strings.Contains(item.Detail, "review") {
		t.Fatalf("necessary_nodes_ready = %+v, want failure naming review", item)
	}
}

func TestEvaluateCompletionAcceptsAllNecessaryNodesSettled(t *testing.T) {
	f := newCompletionFixture(t, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "done"}, "")
	f.run.Graph.Nodes = append(f.run.Graph.Nodes, wfNode("review", NodeKindAgent))
	must(t, f.store.SaveRunflow(context.Background(), f.run), "SaveRunflow")
	f.addAttempt(t, "review", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "ok"}, "")

	report := f.evaluate(t)
	if !report.Passed {
		t.Fatalf("report failed after all necessary nodes settled: %+v", report)
	}
	if len(report.Items) != 1 {
		t.Fatalf("passing declared report shape changed: %+v", report.Items)
	}
}

func TestEvaluateCompletionChecksWorktreeFinishFacts(t *testing.T) {
	ctx := context.Background()
	mainDir := t.TempDir()
	gitForTest(t, mainDir, "init", "-q", "-b", "main")
	gitForTest(t, mainDir, "config", "user.email", "test@example.com")
	gitForTest(t, mainDir, "config", "user.name", "test")
	must(t, os.WriteFile(filepath.Join(mainDir, "README.md"), []byte("base\n"), 0o644), "write readme")
	gitForTest(t, mainDir, "add", "README.md")
	gitForTest(t, mainDir, "commit", "-qm", "base")

	f := newCompletionFixtureAt(t, mainDir, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "done"}, "")

	wt := filepath.Join(t.TempDir(), "task-1")
	gitForTest(t, mainDir, "worktree", "add", "-q", "-b", "task-1", wt)
	task := f.task
	task.CreateWorktree = true
	task.WorktreeBuilt = true
	task.WorktreeBranch = "task-1"
	task.WorktreePath = wt
	must(t, f.store.UpdateTask(ctx, task), "UpdateTask")
	f.task = task

	// 未提交内容必须先拦住。
	must(t, os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("uncommitted\n"), 0o644), "write dirty")
	report := f.evaluate(t)
	if report.Passed {
		t.Fatalf("report passed with uncommitted worktree changes: %+v", report)
	}
	item := completionItem(t, report, "worktree_finish")
	if item.Pass || !strings.Contains(item.Detail, "dirty.txt") {
		t.Fatalf("worktree_finish = %+v, want dirty.txt named", item)
	}

	// 已提交但未合并同样是未收尾。
	gitForTest(t, wt, "add", "dirty.txt")
	gitForTest(t, wt, "commit", "-qm", "task work")
	report = f.evaluate(t)
	if report.Passed {
		t.Fatalf("report passed with unmerged worktree branch: %+v", report)
	}
	item = completionItem(t, report, "worktree_finish")
	if item.Pass || !strings.Contains(item.Detail, "合并") {
		t.Fatalf("worktree_finish = %+v, want unmerged detail", item)
	}

	// 合并后事实成立，完成守卫放行。
	gitForTest(t, mainDir, "merge", "-q", "--no-ff", "-m", "merge task-1", "task-1")
	report = f.evaluate(t)
	if !report.Passed {
		t.Fatalf("report blocked after worktree branch merged: %+v", report)
	}
}

func TestEvaluateCompletionDoesNotRequireWorktreeForPlainTask(t *testing.T) {
	f := newCompletionFixture(t, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done", "summary": "done"}, "")
	report := f.evaluate(t)
	if !report.Passed {
		t.Fatalf("plain task should not be blocked by worktree guard: %+v", report)
	}
	for _, item := range report.Items {
		if item.ID == "worktree_finish" {
			t.Fatalf("plain task should not grow worktree item: %+v", report.Items)
		}
	}
}
