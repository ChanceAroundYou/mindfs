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
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// ownerWorkbenchWorker is the only replaced production port in the workbench
// fixture. It writes only in the explicitly provisioned synthetic Git root.
type ownerWorkbenchWorker struct {
	root       string
	supplement bool
	started    time.Time
	delivered  []time.Duration
	afterReply *mindfs.ProjectContext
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
	second := w.supplement && len(w.executions) == 1
	if second {
		first := w.executions[0]
		if first.Task.ID != e.Task.ID || first.RunflowNode.RunID != e.RunflowNode.RunID || first.RunflowNode.NodeID != e.RunflowNode.NodeID || e.RunflowNode.ExecutionGen != first.RunflowNode.ExecutionGen+1 {
			return mindfs.WorkflowNodeResult{}, fmt.Errorf("supplement not on original task and next generation")
		}
	} else if len(w.executions) != 0 {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("unexpected duplicate worker execution")
	}
	if !second && (!strings.Contains(e.Prompt, "17") || !strings.Contains(e.Prompt, "23")) {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("worker did not receive original task")
	}
	// An immediate worker may finish inside the original user turn. To
	// exercise background delivery specifically, wait for the persisted
	// first answer, without sending a second message or driving the router.
	if w.afterReply != nil {
		wait, cancel := context.WithTimeout(ctx, 165*time.Second)
		defer cancel()
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			page, err := w.app.Kanban.WorkspaceChatPage(wait, *w.afterReply, 0)
			if err != nil {
				return mindfs.WorkflowNodeResult{}, err
			}
			answered := false
			for _, msg := range page.Messages {
				if strings.Contains(msg.Body, "请新建一张普通任务") && msg.State == "processed" && strings.TrimSpace(msg.Answer) != "" {
					answered = true
					break
				}
			}
			if answered {
				break
			}
			select {
			case <-wait.Done():
				return mindfs.WorkflowNodeResult{}, fmt.Errorf("waiting for first workspace reply: %w", wait.Err())
			case <-tick.C:
			}
		}
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %w: %s", args, err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	baseline, err := git("rev-parse", "HEAD")
	if err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	prior, err := git("ls-tree", "--name-only", "HEAD", "--", "notes.md")
	if second {
		if err != nil || baseline != w.commits[0] || prior != "notes.md" {
			return mindfs.WorkflowNodeResult{}, fmt.Errorf("supplement baseline changed")
		}
		info, statErr := os.Lstat(filepath.Join(root, "notes.md"))
		if statErr != nil || !info.Mode().IsRegular() {
			return mindfs.WorkflowNodeResult{}, fmt.Errorf("invalid first delivery")
		}
	} else if err != nil || prior != "" {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("notes.md already tracked at baseline: %q %v", prior, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "notes.md")); !second && !os.IsNotExist(err) {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("notes.md already exists at baseline: %v", err)
	}
	body := "17 × 23 = 391\n"
	if !w.supplement || second {
		body += "验算：17 × (20 + 3) = 340 + 51 = 391\n"
	}
	if err = os.WriteFile(filepath.Join(root, "notes.md"), []byte(body), 0600); err != nil {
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
	show, err := git("show", "--format=commit %H%nsubject %s", "--stat", "HEAD")
	if err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	artifact, err := git("show", "HEAD:notes.md")
	if err != nil {
		return mindfs.WorkflowNodeResult{}, err
	}
	status, err := git("status", "--porcelain", "--untracked-files=no")
	if err != nil || status != "" || !strings.Contains(show, commit) || artifact != strings.TrimSpace(body) {
		return mindfs.WorkflowNodeResult{}, fmt.Errorf("commit verification failed: show=%q artifact=%q status=%q err=%v", show, artifact, status, err)
	}
	report := fmt.Sprintf("工作根：%s\n提交前 $ git rev-parse HEAD\n%s\n提交前 $ git ls-tree --name-only HEAD -- notes.md\n%s\n提交前文件系统检查：notes.md 不存在\n$ git rev-parse HEAD\n%s\n$ git show --format='commit %%H%%nsubject %%s' --stat HEAD\n%s\n$ git show HEAD:notes.md\n%s\n$ git status --porcelain --untracked-files=no\n%s", root, baseline, prior, commit, show, artifact, status)
	if second {
		report = strings.Replace(report, "提交前文件系统检查：notes.md 不存在", "提交前文件系统检查：notes.md 为首版交付", 1)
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
		text := "已在项目 Git 根提交 notes.md；以下命令与输出为实际执行记录：\n" + report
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
	w.delivered = append(w.delivered, time.Since(w.started))
	return mindfs.WorkflowNodeResult{Outcome: mindfs.WorkflowNodeDone, SessionKey: key, Output: map[string]any{"summary": "notes.md 已提交 " + commit, "artifact": "notes.md", "commit": commit, "verification_report": report}}, nil
}

func TestOwnerWorkbenchWorkerIsolation(t *testing.T) {
	root := t.TempDir()
	cmd := exec.Command("git", "-C", root, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	cmd = exec.Command("git", "-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "baseline")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git baseline: %s %v", out, err)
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
