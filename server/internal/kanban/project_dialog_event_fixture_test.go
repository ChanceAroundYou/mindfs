package kanban

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router P2 任务事件投递（G-WTQ）：显式内部事件经收件索引落库，
// 用户原文优先，事件走同一串行回合但不产生用户待答；dispatcher 只在模型真实
// 返回后核实目标与回合再记 processed，撤权/换绑/错误/未知都不重调。

type lcTaskEventAgent struct {
	*projectRequestProbe
	calls atomic.Int64
	mu    sync.Mutex
	fail  error
	blank bool
	run   func(context.Context, RouterAgentRequest)
}

func (a *lcTaskEventAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.calls.Add(1)
	a.mu.Lock()
	fail, blank, run := a.fail, a.blank, a.run
	a.mu.Unlock()
	if run != nil {
		run(ctx, req)
	}
	if fail != nil {
		return RouterAgentResult{}, fail
	}
	res, err := a.projectRequestProbe.lcContextAgent.RunRouterTurn(ctx, req)
	if blank {
		res.FinalText = ""
	}
	return res, err
}

func (a *lcTaskEventAgent) set(fn func(*lcTaskEventAgent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

type lcTaskEventFixture struct {
	svc   *Service
	rs    *RouterService
	root  string
	ref   projectref.ProjectRef
	agent *lcTaskEventAgent
}

func newLCTaskEventFixture(t *testing.T, projectID string) *lcTaskEventFixture {
	t.Helper()
	probe := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	probe.inspect = func(context.Context, RouterAgentRequest) {}
	agent := &lcTaskEventAgent{projectRequestProbe: probe}
	svc, rs, root := newLCService(t, agent)
	return &lcTaskEventFixture{svc: svc, rs: rs, root: root,
		ref: lcRef(root, projectID, "ri-task-event"), agent: agent}
}

func (f *lcTaskEventFixture) store(t *testing.T) *TaskStore {
	t.Helper()
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	return store
}

func (f *lcTaskEventFixture) ensureBinding(t *testing.T, ref projectref.ProjectRef) ProjectContext {
	t.Helper()
	b, err := f.svc.EnsureProjectContext(context.Background(), EnsureProjectContextInput{
		RootID: f.root, Ref: ref, ContextKey: ProjectMainContextKey,
	})
	if err != nil {
		t.Fatalf("EnsureProjectContext: %v", err)
	}
	return b
}

func (f *lcTaskEventFixture) resolveBinding(t *testing.T) ProjectContext {
	t.Helper()
	b, ok, err := f.svc.ResolveProjectContext(context.Background(), f.root, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("ResolveProjectContext ok=%t err=%v", ok, err)
	}
	return b
}

func (f *lcTaskEventFixture) receipt(t *testing.T, requestID string) ProjectInboxReceipt {
	t.Helper()
	r, err := f.store(t).ProjectInbox().GetReceipt(context.Background(), requestID)
	if err != nil {
		t.Fatalf("GetReceipt(%s): %v", requestID, err)
	}
	return r
}

func (f *lcTaskEventFixture) postEvent(t *testing.T, ctx context.Context, binding ProjectContext,
	batch TaskWakeBatch) (ProjectDialogMessage, bool, error) {
	t.Helper()
	return f.svc.PostProjectTaskEvent(ctx, binding, batch)
}

func (f *lcTaskEventFixture) postUser(t *testing.T, clientID, body string) ProjectDialogMessage {
	t.Helper()
	in := lcDeltaUser(body, clientID, "reply-"+clientID, "main")
	in.RootID, in.Ref = f.root, f.ref
	msg, _, err := f.svc.PostProjectDialogMessage(context.Background(), in)
	if err != nil {
		t.Fatalf("post user %s: %v", clientID, err)
	}
	return msg
}

func lcTaskEventBatch(root, requestID string, events ...TaskWakeEvent) TaskWakeBatch {
	return TaskWakeBatch{
		TaskWakeTarget: TaskWakeTarget{UserID: "account", SessionKey: "chat"},
		RootID:         root, RequestID: requestID, Events: events,
	}
}

func lcEventPending(t *testing.T, svc *Service, root, projectID string) []RouterPendingUserInput {
	t.Helper()
	store, err := svc.taskStore(root)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	ledger := routerReplyLedgerForDB(store.db)
	pending, err := ledger.PendingUserInputs(context.Background(), root,
		projectDialogScopeKey(projectID, ProjectMainContextKey))
	if err != nil {
		t.Fatalf("PendingUserInputs: %v", err)
	}
	return pending
}

// 预期立即失败的消费者可能在测试观察到 dialogWake 前就已经注销。
// 这些场景直接等待 done，只有需要继续投递的场景才等常驻消费者就绪。
func lcLaunchServe(rs *RouterService, binding ProjectContext) (context.CancelFunc, chan error) {
	life, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rs.ServeProjectDialog(life, binding) }()
	return cancel, done
}

func lcStartServe(t *testing.T, svc *Service, rs *RouterService, binding ProjectContext) (context.CancelFunc, chan error) {
	t.Helper()
	cancel, done := lcLaunchServe(rs, binding)
	waitForCondition(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return len(svc.dialogWake) == 1
	})
	return cancel, done
}

func lcStopServe(t *testing.T, cancel context.CancelFunc, done chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dispatcher stop = %v, want context.Canceled", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("dispatcher did not stop")
	}
}
