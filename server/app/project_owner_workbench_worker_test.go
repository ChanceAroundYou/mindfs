package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// ownerWorkbenchWorker is the only replaced production port in the workbench
// fixture. It writes only in the explicitly provisioned synthetic Git root.
type ownerWorkbenchWorker struct {
	root       string
	app        *api.AppContext
	mu         sync.Mutex
	executions []mindfs.WorkflowNodeExecution
	commits    []string
}

func (w *ownerWorkbenchWorker) EnsureWorkflowNodeSession(ctx context.Context, e mindfs.WorkflowNodeExecution) (string, error) {
	if e.Task.ID == "" || e.RunflowNode.ID == "" {
		return "", fmt.Errorf("worker identity missing")
	}
	if w.app != nil {
		return w.app.EnsureWorkflowNodeSession(ctx, e)
	}
	return "workbench-worker-" + e.RunflowNode.ID, nil
}

func (w *ownerWorkbenchWorker) RunWorkflowNode(ctx context.Context, e mindfs.WorkflowNodeExecution) (mindfs.WorkflowNodeResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	root, err := filepath.EvalSymlinks(w.root)
	if err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	actual, err := filepath.EvalSymlinks(e.RuntimeRootPath)
	if err != nil || actual != root {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("worker outside isolated root: %q (%v)", e.RuntimeRootPath, err)
	}
	if len(w.executions) != 0 {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("unexpected duplicate worker execution")
	}
	if !strings.Contains(e.Prompt, "17") || !strings.Contains(e.Prompt, "23") {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("worker did not receive original task")
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %w: %s", args, err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if err = os.WriteFile(filepath.Join(root, "notes.md"), []byte("17 × 23 = 391\n验算：17 × (20 + 3) = 340 + 51 = 391\n"), 0600); err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	if _, err = git("add", "--", "notes.md"); err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	if _, err = git("-c", "user.name=Workbench Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "synthetic delivery"); err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	commit, err := git("rev-parse", "HEAD")
	if err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	key := e.RunflowNode.SessionKey
	if w.app != nil {
		manager, err := w.app.GetSessionManager(e.RootID)
		if err != nil {
			return mindfs.WorkflowNodeResult{}, err
		}
		sess, err := manager.Get(ctx, key, 0)
		if err != nil || sess == nil {
			return mindfs.WorkflowNodeResult{}, fmt.Errorf("worker session %q: %v", key, err)
		}
		text := fmt.Sprintf("已在项目 Git 根写入 notes.md 并提交 %s。17 × 23 = 391，验算 17 × (20 + 3) = 340 + 51 = 391。", commit)
		seq, err := manager.AddExchangeForAgentAndGetSeq(ctx, sess, "agent", text, e.Profile.Agent, "", e.Profile.Effort, "")
		if err != nil {
			return mindfs.WorkflowNodeResult{}, err
		}
		if err := manager.AppendBlocks(ctx, key, []session.Block{{Seq: seq, Pos: 0, Type: session.BlockTypeText, Text: text, Step: 1}}); err != nil {
			return mindfs.WorkflowNodeResult{}, err
		}
	} else {
		key = "workbench-worker-" + e.RunflowNode.ID
	}
	w.executions = append(w.executions, e)
	w.commits = append(w.commits, commit)
	return mindfs.WorkflowNodeResult{Outcome: mindfs.WorkflowNodeDone, SessionKey: key, Output: map[string]any{"summary": "notes.md 已提交 " + commit, "artifact": "notes.md", "commit": commit}}, nil
}

func TestOwnerWorkbenchWorkerIsolation(t *testing.T) {
	root := t.TempDir()
	cmd := exec.Command("git", "-C", root, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	w := &ownerWorkbenchWorker{root: root}
	e := mindfs.WorkflowNodeExecution{RuntimeRootPath: t.TempDir(), Prompt: "17 × 23", Task: mindfs.Task{ID: "synthetic-task"}, RunflowNode: mindfs.RunflowNode{ID: "synthetic-node"}}
	if _, err := w.RunWorkflowNode(t.Context(), e); err == nil {
		t.Fatal("accepted an unrelated root")
	}
	e.RuntimeRootPath = root
	if _, err := w.EnsureWorkflowNodeSession(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunWorkflowNode(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunWorkflowNode(t.Context(), e); err == nil {
		t.Fatal("accepted duplicate execution")
	}
	if len(w.commits) != 1 || len(w.executions) != 1 {
		t.Fatal("missing execution evidence")
	}
}
