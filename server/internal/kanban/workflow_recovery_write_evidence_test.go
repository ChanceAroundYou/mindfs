package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeEvidenceFixture(t *testing.T, name string) (*Service, string, *WorkflowRun, *TaskStore, Task, NodeRun, string, time.Time) {
	t.Helper()
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-"+name)
	nr := workflowAttemptNodeRun(run, run.Graph.Nodes[0])
	claimed, won, err := store.ClaimWorkflowNodeRun(ctx, nr)
	if err != nil || !won {
		t.Fatalf("claim: won=%v err=%v", won, err)
	}
	started := time.Now().UTC()
	if err := store.BeginWorkflowNodeRun(ctx, claimed, started); err != nil {
		t.Fatalf("BeginWorkflowNodeRun: %v", err)
	}
	if err := store.BindWorkflowNodeSession(ctx, claimed, "sess-"+name); err != nil {
		t.Fatalf("BindWorkflowNodeSession: %v", err)
	}
	claimed, err = store.WorkflowNodeRunByKey(ctx, run.ID, claimed.NodeID, "", 0, 1)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByKey: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	setTaskWorktreePath(t, store, task.ID, dir)
	claimed.WorktreePath = dir
	return svc, root.ID, run, store, task, claimed, dir, started
}

func touchAfter(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
}

func TestNodeRunWorkspaceWritesSinceStart(t *testing.T) {
	ctx := context.Background()
	_, _, _, store, task, nr, dir, started := writeEvidenceFixture(t, "scan")
	t.Run("untouched tree has no evidence", func(t *testing.T) {
		wrote, known := (&Service{}).nodeRunWorkspaceWritesSinceStart(ctx, store, task.ID, nr)
		if !known || wrote {
			t.Fatalf("wrote=%v known=%v, want no evidence but known", wrote, known)
		}
	})
	t.Run("write after start is evidence", func(t *testing.T) {
		touchAfter(t, filepath.Join(dir, "src", "main.go"), started.Add(time.Second))
		wrote, known := (&Service{}).nodeRunWorkspaceWritesSinceStart(ctx, store, task.ID, nr)
		if !known || !wrote {
			t.Fatalf("wrote=%v known=%v, want evidence", wrote, known)
		}
	})
	t.Run("git metadata is ignored", func(t *testing.T) {
		empty := t.TempDir()
		touchAfter(t, filepath.Join(empty, ".git", "index"), started.Add(2*time.Second))
		nr2 := nr
		nr2.WorktreePath = empty
		wrote, known := (&Service{}).nodeRunWorkspaceWritesSinceStart(ctx, store, task.ID, nr2)
		if !known || wrote {
			t.Fatalf("wrote=%v known=%v, .git must not count", wrote, known)
		}
	})
	t.Run("zero started_at is unknown", func(t *testing.T) {
		nr2 := nr
		nr2.StartedAt = time.Time{}
		wrote, known := (&Service{}).nodeRunWorkspaceWritesSinceStart(ctx, store, task.ID, nr2)
		if known || wrote {
			t.Fatalf("wrote=%v known=%v, want unknown", wrote, known)
		}
	})
}

// 会话不存在且工作区自 StartedAt 后没有任何写入：没有副作用可重放，重排而不是挂起。
func TestStartupRequeuesWhenSessionGoneAndWorkspaceUntouched(t *testing.T) {
	ctx := context.Background()
	svc, rootID, run, store, task, _, _, _ := writeEvidenceFixture(t, "no-write")
	svc.SetWorkflowNodeRunner(newRuntimeRunner(-1))
	plan, err := svc.RecoverOnStartupForRoot(ctx, rootID, fakeSessionProbe{found: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if plan.NeedsUser || len(plan.ResumeNodeRunIDs) != 1 {
		t.Fatalf("plan = %+v, want one requeue without needs-user", plan)
	}
	evs, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents: %v", err)
	}
	if reason := lastEventReason(evs, WorkflowEventNodeRequeued); reason != "startup_no_write_evidence" {
		t.Fatalf("requeue reason = %q, want startup_no_write_evidence", reason)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status == StatusWaitingUser {
		t.Fatalf("task status = %q, requeue must not need user", after.Status)
	}
}

// 会话不存在但工作区在 started 之后被改过：副作用可能已经发生，保持不重放。
func TestStartupKeepsUnknownWhenWorkspaceHasWrites(t *testing.T) {
	ctx := context.Background()
	svc, rootID, _, _, _, _, dir, started := writeEvidenceFixture(t, "wrote")
	svc.SetWorkflowNodeRunner(newRuntimeRunner(-1))
	touchAfter(t, filepath.Join(dir, "out.txt"), started.Add(time.Second))
	plan, err := svc.RecoverOnStartupForRoot(ctx, rootID, fakeSessionProbe{found: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if !plan.NeedsUser || len(plan.ResumeNodeRunIDs) != 0 {
		t.Fatalf("plan = %+v, want needs-user without replay", plan)
	}
}
func lastEventReason(events []WorkflowRunEvent, typ string) string {
	reason := ""
	for _, ev := range events {
		if ev.Type != typ {
			continue
		}
		if v, ok := ev.Payload["reason"].(string); ok {
			reason = v
		}
	}
	return reason
}
