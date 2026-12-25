package kanban

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
)

type terminalFakeSession struct {
	key     string
	root    string
	lease   *types.WorkerLease
	closed  bool
	sends   int
	lastMsg string
}

func (s *terminalFakeSession) SendMessage(ctx context.Context, content string) error {
	if err := s.lease.CheckActive(); err != nil {
		return err
	}
	if s.closed {
		return errors.New("session closed")
	}
	s.lastMsg = content
	s.sends++
	return nil
}
func (s *terminalFakeSession) AnswerQuestion(context.Context, types.AskUserAnswer) error { return nil }
func (s *terminalFakeSession) CurrentModel() string                                     { return "sonnet" }
func (s *terminalFakeSession) SetModel(context.Context, string) error                    { return nil }
func (s *terminalFakeSession) ListModels(context.Context) (types.ModelList, error)       { return types.ModelList{}, nil }
func (s *terminalFakeSession) SetMode(context.Context, string) error                     { return nil }
func (s *terminalFakeSession) SetPlanMode(context.Context, bool) error                   { return nil }
func (s *terminalFakeSession) ListModes(context.Context) (types.ModeList, error)         { return types.ModeList{}, nil }
func (s *terminalFakeSession) ListCommands(context.Context) (types.CommandList, error)   { return types.CommandList{}, nil }
func (s *terminalFakeSession) CancelCurrentTurn() error                                 { return nil }
func (s *terminalFakeSession) OnUpdate(func(types.Event))                               {}
func (s *terminalFakeSession) SessionID() string                                         { return s.key }
func (s *terminalFakeSession) ContextWindow(context.Context) (types.ContextWindow, error) {
	return types.ContextWindow{}, nil
}
func (s *terminalFakeSession) Close() error { s.closed = true; return nil }
func (s *terminalFakeSession) ProcessID() int { return 0 }

func newTerminalWorkerPool(t *testing.T) *agent.Pool {
	t.Helper()
	p := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK}}})
	p.SetClaudeOpenerForTest(func(_ context.Context, opts claude.OpenOptions) (types.Session, error) {
		return &terminalFakeSession{key: opts.SessionKey, root: opts.RootPath}, nil
	})
	return p
}

func terminalWorkerFixture(t *testing.T) (context.Context, *agent.Pool, *Service, Task, string, string) {
	t.Helper()
	ctx := context.Background()
	rootDir := t.TempDir()
	root := fs.NewRootInfo("tw-root", "tw-root", rootDir)
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	svc := NewService(multiRootProvider{root.ID: root})
	svc.stores = map[string]*TaskStore{root.ID: store}

	task := Task{ID: "tw-task", RootID: root.ID, Name: "terminal worker", Status: StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if _, err := store.CreateTask(ctx, task, TaskEvent{ID: "tw-task-created", TaskID: task.ID, Type: "created", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	sessionKey := "tw-session"
	run := &Runflow{ID: "tw-run", TaskID: task.ID, Revision: 1, Graph: WorkflowDefinition{Defaults: &WorkflowDefaults{Model: "sonnet"}, Nodes: []WorkflowNode{{ID: "impl", Kind: "agent", Name: "impl"}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	node := RunflowNode{ID: "tw-node", RunID: run.ID, NodeID: "impl", Status: RunflowNodePending}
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
	p := newTerminalWorkerPool(t)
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
	lease, ok := p.WorkerLeaseForTest(sessionKey)
	if !ok || lease == nil {
		t.Fatalf("no worker lease for %s", sessionKey)
	}
	fs.lease = lease
	return fs, lease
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
	if err := sess.SendMessage(ctx, "late"); err == nil {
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
	// 复现缺口：代用 revoker 测试会过，但正常装配未绑定 Pool.RevokeWorker 时，
	// Complete/Cancel 后旧委托仍可操作。
	t.Run("complete_revoke_via_real_pool", func(t *testing.T) {
		ctx, p, svc, task, rootDir, sessionKey := terminalWorkerFixture(t)
		sess, lease := openTerminalBoundedSession(t, ctx, p, rootDir, sessionKey, "dlg-tw")

		// 正常装配路径：按 root 绑定真实 Pool 撤权端口（与 workspace_build.go 一致）。
		svc.SetStopScopeWorkerRevoker(task.RootID, p)

		detail, err := svc.Complete(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "done"})
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if detail.Task.Status != StatusSuccess {
			t.Fatalf("status=%s want success", detail.Task.Status)
		}
		assertTerminalWorkerRevoked(t, ctx, p, sess, lease, rootDir, sessionKey, "dlg-tw")

		// 其他活动委托不受影响。
		other, otherLease := openTerminalBoundedSession(t, ctx, p, rootDir, "tw-other", "dlg-other")
		if err := otherLease.CheckActive(); err != nil {
			t.Fatalf("other lease active err=%v", err)
		}
		if err := other.SendMessage(ctx, "ok"); err != nil {
			t.Fatalf("other send err=%v", err)
		}
	})

	t.Run("cancel_revoke_via_real_pool", func(t *testing.T) {
		ctx, p, svc, task, rootDir, sessionKey := terminalWorkerFixture(t)
		sess, lease := openTerminalBoundedSession(t, ctx, p, rootDir, sessionKey, "dlg-tw")

		// 正常装配路径：按 root 绑定真实 Pool 撤权端口（与 workspace_build.go 一致）。
		svc.SetStopScopeWorkerRevoker(task.RootID, p)

		res, err := svc.ApplyStopScope(ctx, StopScopeRequest{
			Kind: StopScopeCancelTask, RootID: task.RootID, TaskID: task.ID, Actor: "alice", Reason: "stop",
		})
		if err != nil {
			t.Fatalf("ApplyStopScope(cancel): %v", err)
		}
		// Cancel task 走封板+撤权；确认完成后 state=confirmed（sealed 表示未确认资源）。
		if res.Scope.State != "confirmed" && res.Scope.State != "applied" {
			t.Fatalf("stop scope state=%s want confirmed/applied", res.Scope.State)
		}
		got, err := NewTaskStore(fs.NewRootInfo(task.RootID, task.RootID, rootDir))
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		defer got.Close()
		after, err := got.GetTask(ctx, task.ID)
		if err != nil || after.Status != StatusCancelled {
			t.Fatalf("task after cancel = %+v err=%v", after, err)
		}
		assertTerminalWorkerRevoked(t, ctx, p, sess, lease, rootDir, sessionKey, "dlg-tw")
	})
}

var _ = io.Discard
