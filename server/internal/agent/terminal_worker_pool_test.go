package agent_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

type terminalFakeSession struct {
	types.Session
	lease  *types.WorkerLease
	closed bool
}

func (s *terminalFakeSession) SendMessage(context.Context, string) error {
	if err := s.lease.CheckActive(); err != nil {
		return err
	}
	if s.closed {
		return errors.New("session closed")
	}
	return nil
}
func (s *terminalFakeSession) ProcessID() int { return 0 }
func (s *terminalFakeSession) Close() error   { s.closed = true; return nil }

type terminalRoot struct{ root fs.RootInfo }

func (r terminalRoot) ListRoots() []fs.RootInfo { return []fs.RootInfo{r.root} }
func (r terminalRoot) GetRoot(id string) (fs.RootInfo, error) {
	if id != r.root.ID {
		return fs.RootInfo{}, errors.New("unknown root")
	}
	return r.root, nil
}

func terminalWorkerFixture(t *testing.T) (context.Context, *agent.Pool, *kanban.Service, kanban.Task, string, string) {
	t.Helper()
	ctx := context.Background()
	rootDir := t.TempDir()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("tw-root", "tw-root", rootDir)
	p := agent.NewTerminalTestPool(func(_ context.Context, opts claude.OpenOptions) (types.Session, error) {
		return &terminalFakeSession{lease: opts.WorkerLease}, nil
	})
	t.Cleanup(p.CloseAll)
	svc := kanban.NewService(terminalRoot{root})
	svc.WorkerRevoker = p
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	task := kanban.Task{ID: "tw-task", RootID: root.ID, Name: "terminal worker", Status: kanban.StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if _, err := store.CreateTask(ctx, task, kanban.TaskEvent{ID: "tw-task-created", TaskID: task.ID, Type: "created", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	sessionKey := "tw-session"
	run := &kanban.Runflow{ID: "tw-run", TaskID: task.ID, Revision: 1, Graph: kanban.WorkflowDefinition{Defaults: &kanban.WorkflowDefaults{Model: "sonnet"}, Nodes: []kanban.WorkflowNode{{ID: "impl", Kind: "agent", Name: "impl"}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	node := kanban.RunflowNode{ID: "tw-node", RunID: run.ID, NodeID: "impl", Status: kanban.RunflowNodePending}
	claimed, won, err := store.ClaimRunflowNode(ctx, node)
	if err != nil || !won {
		t.Fatalf("ClaimRunflowNode won=%v err=%v", won, err)
	}
	now := time.Now().UTC()
	if err := store.BeginRunflowNode(ctx, claimed, now); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	if err := store.BindWorkflowNodeSession(ctx, claimed, sessionKey); err != nil {
		t.Fatalf("BindWorkflowNodeSession: %v", err)
	}
	if err := svc.BindStopScopeWorker(ctx, task.RootID, task.ID, claimed.ID, "dlg-tw", "alice"); err != nil {
		t.Fatalf("BindStopScopeWorker: %v", err)
	}

	return ctx, p, svc, task, rootDir, sessionKey
}

func openTerminalBoundedSession(t *testing.T, ctx context.Context, p *agent.Pool, rootDir, sessionKey, delegationID string) (*terminalFakeSession, *types.WorkerLease) {
	t.Helper()
	sess, err := p.GetOrCreate(ctx, types.OpenSessionInput{
		AgentName:  "claude",
		SessionKey: sessionKey,
		RootPath:   rootDir,
		WorkerBoundary: &types.WorkerBoundary{
			DelegationID:  delegationID,
			Actor:         "alice",
			Duty:          types.WorkerDutyReadOnly,
			WorkspaceRoot: rootDir,
		},
	})
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	fs, ok := sess.(*terminalFakeSession)
	if !ok {
		t.Fatalf("session type = %T", sess)
	}
	if fs.lease == nil {
		t.Fatal("missing adapter lease")
	}
	if err := fs.SendMessage(ctx, "before"); err != nil {
		t.Fatal(err)
	}
	return fs, fs.lease
}

func assertTerminalWorkerRevoked(t *testing.T, ctx context.Context, p *agent.Pool, sess *terminalFakeSession, lease *types.WorkerLease, rootDir, sessionKey, delegationID string) {
	t.Helper()
	if err := lease.CheckActive(); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("lease.CheckActive err=%v, want ErrWorkerBoundaryRevoked", err)
	}
	if err := lease.AuthorizeTool("Read"); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("lease.AuthorizeTool err=%v, want ErrWorkerBoundaryRevoked", err)
	}
	if err := lease.AuthorizeWrite(ctx, filepath.Join(rootDir, "late.txt"), "Write"); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("lease.AuthorizeWrite err=%v, want ErrWorkerBoundaryRevoked", err)
	}
	if !sess.closed {
		t.Fatal("revoked session still open")
	}
	if err := sess.SendMessage(ctx, "late"); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatal("old session SendMessage should fail after terminal revoke")
	}
	_, err := p.GetOrCreate(ctx, types.OpenSessionInput{
		AgentName:  "claude",
		SessionKey: sessionKey + "-reclaim",
		RootPath:   rootDir,
		WorkerBoundary: &types.WorkerBoundary{
			DelegationID:  delegationID,
			Actor:         "alice",
			Duty:          types.WorkerDutyReadOnly,
			WorkspaceRoot: rootDir,
		},
	})
	if !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("reclaim err=%v, want ErrWorkerBoundaryRevoked", err)
	}
}

func TestLCTerminalWorkerPool(t *testing.T) {
	for _, terminal := range []string{"complete", "cancel"} {
		t.Run(terminal, func(t *testing.T) {
			ctx, p, svc, task, rootDir, sessionKey := terminalWorkerFixture(t)
			sess, lease := openTerminalBoundedSession(t, ctx, p, rootDir, sessionKey, "dlg-tw")
			other, otherLease := openTerminalBoundedSession(t, ctx, p, rootDir, "tw-other", "dlg-other")
			want := kanban.StatusSuccess
			if terminal == "complete" {
				if _, err := svc.Complete(ctx, kanban.MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "done"}); err != nil {
					t.Fatal(err)
				}
			} else {
				want = kanban.StatusCancelled
				res, err := svc.ApplyStopScope(ctx, kanban.StopScopeRequest{Kind: kanban.StopScopeCancelTask, RootID: task.RootID, TaskID: task.ID, Actor: "alice", Reason: "stop"})
				if err != nil {
					t.Fatal(err)
				}
				if res.Scope.State != "confirmed" || len(res.WorkerRevocations) != 1 || !res.WorkerRevocations[0].Isolated {
					t.Fatalf("cancel: %+v", res)
				}
			}
			store, err := svc.TaskStoreForRoot(task.RootID)
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.GetTask(ctx, task.ID)
			if err != nil || after.Status != want {
				t.Fatalf("task after %s = %+v err=%v", terminal, after, err)
			}
			assertTerminalWorkerRevoked(t, ctx, p, sess, lease, rootDir, sessionKey, "dlg-tw")
			if err := otherLease.CheckActive(); err != nil {
				t.Fatal(err)
			}
			if err := other.SendMessage(ctx, "ok"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
