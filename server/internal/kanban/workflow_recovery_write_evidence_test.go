package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeEvidenceFixture(t *testing.T, name string) (*Service, string, *Runflow, *TaskStore, Task, RunflowNode, string, time.Time) {
	t.Helper()
	ctx := context.Background()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), "run-"+name)
	nr := workflowTopLevelNode(run, run.Graph.Nodes[0])
	claimed, won, err := store.ClaimRunflowNode(ctx, nr)
	if err != nil || !won {
		t.Fatalf("claim: won=%v err=%v", won, err)
	}
	started := time.Now().UTC()
	if err := store.BeginRunflowNode(ctx, claimed, started); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	if err := store.BindWorkflowNodeSession(ctx, claimed, "sess-"+name); err != nil {
		t.Fatalf("BindWorkflowNodeSession: %v", err)
	}
	claimed, err = store.RunflowNodeByKey(ctx, run.ID, claimed.NodeID, "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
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

func TestRunflowNodeWorkspaceWritesSinceStart(t *testing.T) {
	ctx := context.Background()
	_, _, _, store, task, nr, dir, started := writeEvidenceFixture(t, "scan")
	t.Run("untouched tree has no evidence", func(t *testing.T) {
		wrote, known := (&Service{}).runflowNodeWorkspaceWritesSinceStart(ctx, store, task.ID, nr)
		if !known || wrote {
			t.Fatalf("wrote=%v known=%v, want no evidence but known", wrote, known)
		}
	})
	t.Run("write after start is evidence", func(t *testing.T) {
		touchAfter(t, filepath.Join(dir, "src", "main.go"), started.Add(time.Second))
		wrote, known := (&Service{}).runflowNodeWorkspaceWritesSinceStart(ctx, store, task.ID, nr)
		if !known || !wrote {
			t.Fatalf("wrote=%v known=%v, want evidence", wrote, known)
		}
	})
	t.Run("git metadata is ignored", func(t *testing.T) {
		empty := t.TempDir()
		touchAfter(t, filepath.Join(empty, ".git", "index"), started.Add(2*time.Second))
		nr2 := nr
		nr2.WorktreePath = empty
		wrote, known := (&Service{}).runflowNodeWorkspaceWritesSinceStart(ctx, store, task.ID, nr2)
		if !known || wrote {
			t.Fatalf("wrote=%v known=%v, .git must not count", wrote, known)
		}
	})
	t.Run("zero started_at is unknown", func(t *testing.T) {
		nr2 := nr
		nr2.StartedAt = time.Time{}
		wrote, known := (&Service{}).runflowNodeWorkspaceWritesSinceStart(ctx, store, task.ID, nr2)
		if known || wrote {
			t.Fatalf("wrote=%v known=%v, want unknown", wrote, known)
		}
	})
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
	if !plan.NeedsUser || len(plan.ResumeRunflowNodeIDs) != 0 {
		t.Fatalf("plan = %+v, want needs-user without replay", plan)
	}
}

// 用内存 runner 的调用账本模拟工作区外副作用，第一次执行已发生，终态未落库。
func TestStartupExternalEffectNoReplay(t *testing.T) {
	for _, tc := range []struct {
		name         string
		probe        fakeSessionProbe
		priorRequeue string
	}{
		{"missing", fakeSessionProbe{}, ""},
		{"unconfirmed", fakeSessionProbe{found: true}, ""},
		{"resumable", fakeSessionProbe{found: true, resumable: true}, ""},
		{"legacy-no-write", fakeSessionProbe{}, "startup_no_write_evidence"},
		{"legacy-resumable", fakeSessionProbe{}, "startup_session_resumable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			svc, root, run, store, task, n, dir, _ := writeEvidenceFixture(t, tc.name)
			runner := newRuntimeRunner(-1)
			svc.SetWorkflowNodeRunner(runner)
			must(t, store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false), "running")
			_, err := runner.RunWorkflowNode(ctx, WorkflowNodeExecution{RunflowNode: n, Prompt: "external effect"})
			must(t, err, "original dispatch")
			files, err := os.ReadDir(dir)
			must(t, err, "workspace")
			if len(files) != 0 || runner.calls() != 1 {
				t.Fatal("expected one external effect and no workspace writes")
			}
			if tc.priorRequeue != "" {
				changed, err := store.RequeueRunflowNode(ctx, n, tc.priorRequeue)
				if err != nil || !changed {
					t.Fatalf("seed historical requeue: %v %v", changed, err)
				}
				n, err = store.RunflowNodeByID(ctx, n.ID)
				must(t, err, "requeued row")
				if err := store.BeginRunflowNode(ctx, n, time.Now()); !errors.Is(err, ErrRunflowNodeNotPending) {
					t.Fatalf("legacy row dispatch before startup: %v", err)
				}
			}
			for i := 0; i < 3; i++ {
				plan, err := svc.RecoverOnStartupForRoot(ctx, root, tc.probe)
				must(t, err, "startup")
				waitRuntimeIdle(t, svc, root, task.ID)
				got, err := store.RunflowNodeByID(ctx, n.ID)
				must(t, err, "row")
				if len(plan.ResumeRunflowNodeIDs) != 0 || i == 0 && !plan.NeedsUser {
					t.Fatalf("unexpected recovery plan: %+v", plan)
				}
				if got.ExecutionGen != n.ExecutionGen || got.BindingVersion != n.BindingVersion || got.SessionKey != n.SessionKey {
					t.Fatalf("identity changed: %+v", got)
				}
				if runner.calls() != 1 || got.Status != RunflowNodePending || got.PendingReason != RunflowNodePendingReasonRecoveryRequired || !workflowNodeParked(got.Output) {
					t.Fatalf("startup=%d effects=%d gen=%d->%d status=%s reason=%v", i+1, runner.calls(), n.ExecutionGen, got.ExecutionGen, got.Status, got.Output["reason"])
				}
				for range 3 {
					must(t, svc.WakeRunflow(ctx, root, task.ID, "duplicate"), "wake")
				}
				waitRuntimeIdle(t, svc, root, task.ID)
			}
			evs, err := store.ListRunflowEvents(ctx, run.ID)
			must(t, err, "ledger")
			unknown := 0
			for _, ev := range evs {
				if ev.RunflowNodeID == n.ID && ev.Type == WorkflowEventNodeUnknown {
					unknown++
					want := "startup_ambiguous_side_effect"
					if tc.priorRequeue != "" {
						want = "legacy_auto_restore_original_result_unknown"
					}
					if ev.Payload["reason"] != want {
						t.Fatalf("got recovery reason %v want %s", ev.Payload["reason"], want)
					}
				}
			}
			if unknown != 1 || runner.calls() != 1 {
				t.Fatalf("unknown=%d effects=%d", unknown, runner.calls())
			}
		})
	}
}

func TestStartupUnboundSnapshotAfterSessionBind(t *testing.T) {
	ctx := t.Context()
	_, _, store, _, run := newRuntimeHarness(t, agentGraph("build"), "bind-race")
	row, won, err := store.ClaimRunflowNode(ctx, workflowTopLevelNode(run, run.Graph.Nodes[0]))
	if err != nil || !won {
		t.Fatal(won, err)
	}
	must(t, store.BeginRunflowNode(ctx, row, time.Now()), "begin")
	snapshot, err := store.RunflowNodeByID(ctx, row.ID)
	must(t, err, "snapshot")
	must(t, store.BindWorkflowNodeSession(ctx, snapshot, "bound"), "bind")
	changed, err := store.RequeueRunflowNode(ctx, snapshot, "startup_started_without_session")
	if err != nil || changed {
		t.Fatalf("stale unbound requeue changed=%v err=%v", changed, err)
	}
}
