package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodes"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/webpush"
)

type lcSupervisorCall struct {
	TurnID     string
	ProjectID  string
	ContextKey string
	SessionKey string
	Revision   int64
}

type lcSupervisorAgent struct {
	mu        sync.Mutex
	calls     []lcSupervisorCall
	failNext  bool
	blockNext chan struct{}
	started   chan lcSupervisorCall
	canceled  chan struct{}
}

func newLCSupervisorAgent() *lcSupervisorAgent {
	return &lcSupervisorAgent{
		started:  make(chan lcSupervisorCall, 64),
		canceled: make(chan struct{}, 4),
	}
}

func (a *lcSupervisorAgent) RunRouterTurn(ctx context.Context, req kanban.RouterAgentRequest) (kanban.RouterAgentResult, error) {
	turn, ok := kanban.ProjectContextTurnFromContext(ctx)
	if !ok || turn == nil {
		return kanban.RouterAgentResult{}, errors.New("missing project context turn")
	}
	call := lcSupervisorCall{
		TurnID: turn.TurnID, ProjectID: turn.ProjectID, ContextKey: turn.ContextKey,
		SessionKey: turn.SessionKey, Revision: turn.Ref.Revision,
	}
	a.mu.Lock()
	a.calls = append(a.calls, call)
	fail := a.failNext
	if fail {
		a.failNext = false
	}
	block := a.blockNext
	if block != nil {
		a.blockNext = nil
	}
	a.mu.Unlock()
	select {
	case a.started <- call:
	case <-ctx.Done():
		a.noteCanceled()
		return kanban.RouterAgentResult{}, ctx.Err()
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			a.noteCanceled()
			return kanban.RouterAgentResult{}, ctx.Err()
		}
	}
	if fail {
		return kanban.RouterAgentResult{}, errors.New("fake agent failure")
	}
	return kanban.RouterAgentResult{
		SessionKey: req.SessionKey, FinalText: "reply:" + turn.ContextKey,
		ConfigDir: "cfg:" + turn.ContextKey, Cwd: "cwd:" + turn.ContextKey,
	}, nil
}

func (a *lcSupervisorAgent) CloseRouterSession(context.Context, string, string) error {
	return nil
}

func (a *lcSupervisorAgent) noteCanceled() {
	select {
	case a.canceled <- struct{}{}:
	default:
	}
}

func (a *lcSupervisorAgent) setFailNext() {
	a.mu.Lock()
	a.failNext = true
	a.mu.Unlock()
}

func (a *lcSupervisorAgent) setBlockNext(ch chan struct{}) {
	a.mu.Lock()
	a.blockNext = ch
	a.mu.Unlock()
}

func (a *lcSupervisorAgent) snapshotCalls() []lcSupervisorCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]lcSupervisorCall(nil), a.calls...)
}

func (a *lcSupervisorAgent) nextStarted(t *testing.T) lcSupervisorCall {
	t.Helper()
	select {
	case call := <-a.started:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("agent turn did not start")
		return lcSupervisorCall{}
	}
}

func lcWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
func lcBuildAuthorizedWorkspace(t *testing.T, ctx context.Context, shared sharedServices,
	mode kanban.RouterMode, fakeAgent *lcSupervisorAgent, grant *kanban.ProjectDialogReadGrant) *api.AppContext {
	t.Helper()
	shared.routerConfig = kanban.RouterConfig{
		Mode: mode, Agent: "claude", Effort: "low",
		TurnTimeout: 20 * time.Second, IdleClose: time.Hour,
	}
	prev := workspaceBuildTestSeam
	workspaceBuildTestSeam.routerAgent = func(*api.AppContext) kanban.RouterAgent { return fakeAgent }
	workspaceBuildTestSeam.readGrant = func(*api.AppContext) *kanban.ProjectDialogReadGrant { return grant }
	defer func() { workspaceBuildTestSeam = prev }()
	mgr := newWorkspaceManager(ctx, shared)
	ws, err := mgr.Workspace(shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	return ws
}

func lcPostDialog(t *testing.T, svc *kanban.Service, rootID string, ref projectref.ProjectRef,
	contextKey, clientID, body string) kanban.ProjectDialogMessage {
	t.Helper()
	msg, created, err := svc.PostProjectDialogMessage(context.Background(), kanban.ProjectDialogMessageInput{
		RootID: rootID, Ref: ref, ContextKey: contextKey, Body: body,
		ClientMessageID: clientID, ReplyID: "reply-" + clientID,
		Source: "desktop", Timeline: "main",
	})
	if err != nil || !created {
		t.Fatalf("post %s: created=%v err=%v", clientID, created, err)
	}
	return msg
}
func lcReceiptState(t *testing.T, svc *kanban.Service, rootID, msgID string) kanban.ProjectInboxState {
	t.Helper()
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	receipt, err := store.ProjectInbox().GetReceipt(context.Background(), "dialog:"+msgID)
	if err != nil {
		t.Fatalf("GetReceipt(%s): %v", msgID, err)
	}
	return receipt.State
}

func lcWaitProcessed(t *testing.T, svc *kanban.Service, rootID string, msgs ...kanban.ProjectDialogMessage) {
	t.Helper()
	for _, msg := range msgs {
		lcWaitFor(t, "receipt processed "+msg.ClientMessageID, func() bool {
			return lcReceiptState(t, svc, rootID, msg.ID) == kanban.ProjectInboxProcessed
		})
	}
}

func lcStatusFor(svc *kanban.Service, projectID string) (kanban.ProjectDialogDispatcherStatus, bool) {
	for _, st := range svc.ProjectDialogSupervisorStatus() {
		if st.ProjectID == projectID {
			return st, true
		}
	}
	return kanban.ProjectDialogDispatcherStatus{}, false
}

func lcTurnIDs(calls []lcSupervisorCall) []string {
	out := make([]string, len(calls))
	for i, call := range calls {
		out[i] = call.TurnID
	}
	return out
}

func TestLCProjectDialogDispatcherLifecycle(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	configRoot := filepath.Join(cfgDir, "mindfs")
	if err := os.MkdirAll(configRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, "login.json"),
		[]byte(`{"password":"root-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.EnsureStoreAt(filepath.Join(configRoot, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	prefs, err := preferences.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	nodeStore, err := nodes.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	shared := sharedServices{
		auth: authStore, prefs: prefs, nodes: nodeStore,
		webPush: webpush.NewService(webpush.Config{}, webpush.NewStoreAt(configRoot)),
		pool:    agent.NewPool(agent.Config{}),
	}
	projectDir := filepath.Join(t.TempDir(), "lc-supervisor-project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	readCap := kanban.RouterReadCapability{
		Adapter: "fake", Verified: true, VerifiedAt: time.Now().UTC(),
		ToolPolicyEnforced: true, WorkingDirectoryIsolated: true,
		BuiltinToolsDisabled: true, ExternalToolsDisabled: true,
	}

	// 1) 未授权：主上下文与积压消息落库，但不得启动消费者。
	unauthorizedAgent := newLCSupervisorAgent()
	ctxA, cancelA := context.WithCancel(context.Background())
	t.Cleanup(cancelA)
	wsA := lcBuildAuthorizedWorkspace(t, ctxA, shared, kanban.RouterModeRoute, unauthorizedAgent, nil)
	root, err := wsA.Dirs.Upsert(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	refBacklog := projectref.ProjectRef{
		ProjectID: "lc-proj-backlog", NodeID: "node-lc", RootID: root.ID,
		RootInstance: "ri-lc-1", Revision: 1,
	}
	if _, err := wsA.Kanban.EnsureProjectContext(ctxA, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: refBacklog, ContextKey: kanban.ProjectMainContextKey,
	}); err != nil {
		t.Fatal(err)
	}
	backlogA := lcPostDialog(t, wsA.Kanban, root.ID, refBacklog, kanban.ProjectMainContextKey, "backlog-a", "积压一")
	backlogB := lcPostDialog(t, wsA.Kanban, root.ID, refBacklog, kanban.ProjectMainContextKey, "backlog-b", "积压二")
	taskKey := kanban.ProjectTaskContextKey("task-ignore")
	if _, err := wsA.Kanban.EnsureProjectContext(ctxA, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: refBacklog, ContextKey: taskKey,
	}); err != nil {
		t.Fatal(err)
	}
	taskMsg := lcPostDialog(t, wsA.Kanban, root.ID, refBacklog, taskKey, "task-msg", "任务上下文不归主对话监督")
	lcWaitFor(t, "unauthorized supervisor idle", func() bool {
		return len(wsA.Kanban.ProjectDialogSupervisorStatus()) == 0
	})
	time.Sleep(150 * time.Millisecond)
	if calls := unauthorizedAgent.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("unauthorized agent calls=%v, want none", calls)
	}
	if got := lcReceiptState(t, wsA.Kanban, root.ID, backlogA.ID); got != kanban.ProjectInboxReceived {
		t.Fatalf("unauthorized backlog state=%s, want received", got)
	}
	cancelA()
	lcWaitFor(t, "unauthorized supervisor stop", func() bool {
		return len(wsA.Kanban.ProjectDialogSupervisorStatus()) == 0
	})

	grantBacklog := &kanban.ProjectDialogReadGrant{
		ActorID: "lc-owner", ProjectID: refBacklog.ProjectID,
		RootInstance: refBacklog.RootInstance, RootPath: projectDir,
		Capability: readCap, ExpiresAt: time.Now().Add(time.Hour),
	}

	// 2) 授权重启：先恢复启动积压，再观察错误退避、并发通知、换绑与取消。
	agentB := newLCSupervisorAgent()
	ctxB, cancelB := context.WithCancel(context.Background())
	t.Cleanup(cancelB)
	wsB := lcBuildAuthorizedWorkspace(t, ctxB, shared, kanban.RouterModeRoute, agentB, grantBacklog)
	lcWaitProcessed(t, wsB.Kanban, root.ID, backlogA, backlogB)
	if got := lcTurnIDs(agentB.snapshotCalls()); len(got) != 2 ||
		got[0] != "dialog:"+backlogA.ID || got[1] != "dialog:"+backlogB.ID {
		t.Fatalf("startup backlog calls=%v", got)
	}
	if got := lcReceiptState(t, wsB.Kanban, root.ID, taskMsg.ID); got != kanban.ProjectInboxReceived {
		t.Fatalf("non-main context consumed: %s", got)
	}
	binding1, ok, err := wsB.Kanban.ResolveProjectContext(ctxB, root.ID, refBacklog.ProjectID, kanban.ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("resolve binding: ok=%v err=%v", ok, err)
	}
	result, err := wsB.Kanban.ProjectDialogResult(ctxB, binding1, backlogA.ID)
	if err != nil || result.State != kanban.ProjectInboxProcessed || result.Body != "reply:"+kanban.ProjectMainContextKey {
		t.Fatalf("backlog result=%+v err=%v", result, err)
	}

	agentB.setFailNext()
	failedMsg := lcPostDialog(t, wsB.Kanban, root.ID, refBacklog, kanban.ProjectMainContextKey, "fail-once", "真实错误")
	lcWaitFor(t, "consumed before agent error", func() bool {
		return lcReceiptState(t, wsB.Kanban, root.ID, failedMsg.ID) == kanban.ProjectInboxConsumed
	})
	lcWaitFor(t, "observable backoff", func() bool {
		st, ok := lcStatusFor(wsB.Kanban, refBacklog.ProjectID)
		return ok && st.State == kanban.ProjectDialogDispatcherStateBackoff &&
			st.Attempts >= 1 && strings.Contains(st.LastError, "fake agent failure") &&
			!st.NextRetryAt.IsZero()
	})
	if got := lcReceiptState(t, wsB.Kanban, root.ID, failedMsg.ID); got != kanban.ProjectInboxConsumed {
		t.Fatalf("failed message state=%s, want consumed unknown", got)
	}
	afterFail := lcPostDialog(t, wsB.Kanban, root.ID, refBacklog, kanban.ProjectMainContextKey, "after-fail", "退避后继续")
	lcWaitProcessed(t, wsB.Kanban, root.ID, afterFail)
	if got := lcReceiptState(t, wsB.Kanban, root.ID, failedMsg.ID); got != kanban.ProjectInboxConsumed {
		t.Fatalf("failed message re-dispatched: state=%s", got)
	}

	const concurrentPosts = 6
	concurrentMsgs := make([]kanban.ProjectDialogMessage, concurrentPosts)
	var wg sync.WaitGroup
	errCh := make(chan error, concurrentPosts*2)
	for i := 0; i < concurrentPosts; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			msg, created, err := wsB.Kanban.PostProjectDialogMessage(context.Background(), kanban.ProjectDialogMessageInput{
				RootID: root.ID, Ref: refBacklog, Body: "并发通知",
				ClientMessageID: "concurrent-" + string(rune('a'+i)),
				ReplyID:         "reply-concurrent-" + string(rune('a'+i)),
				Source:          "desktop", Timeline: "main",
			})
			if err != nil || !created {
				errCh <- fmt.Errorf("concurrent post failed: %w", err)
				return
			}
			concurrentMsgs[i] = msg
		}()
		go func() {
			defer wg.Done()
			if _, err := wsB.Kanban.EnsureProjectContext(ctxB, kanban.EnsureProjectContextInput{
				RootID: root.ID, Ref: refBacklog, ContextKey: kanban.ProjectMainContextKey,
			}); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	lcWaitProcessed(t, wsB.Kanban, root.ID, concurrentMsgs...)
	seen := map[string]int{}
	for _, call := range agentB.snapshotCalls() {
		seen[call.TurnID]++
	}
	if len(seen) != 2+1+1+concurrentPosts {
		t.Fatalf("unique consumed turns=%d, want %d: %v", len(seen), 2+1+1+concurrentPosts, lcTurnIDs(agentB.snapshotCalls()))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("turn %s called %d times, want once", id, count)
		}
	}

	refRebound := refBacklog
	refRebound.Revision = 2
	binding2, err := wsB.Kanban.EnsureProjectContext(ctxB, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: refRebound, ContextKey: kanban.ProjectMainContextKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	lcWaitFor(t, "rebound binding running", func() bool {
		st, ok := lcStatusFor(wsB.Kanban, refRebound.ProjectID)
		return ok && st.Active && st.Revision == 2 && st.State == kanban.ProjectDialogDispatcherStateRunning
	})
	reboundMsg := lcPostDialog(t, wsB.Kanban, root.ID, refRebound, kanban.ProjectMainContextKey, "rebound", "换绑后消息")
	lcWaitProcessed(t, wsB.Kanban, root.ID, reboundMsg)
	callsB := agentB.snapshotCalls()
	lastCall := callsB[len(callsB)-1]
	if lastCall.TurnID != "dialog:"+reboundMsg.ID || lastCall.Revision != 2 {
		t.Fatalf("rebound call=%+v", lastCall)
	}
	if result, err := wsB.Kanban.ProjectDialogResult(ctxB, binding2, reboundMsg.ID); err != nil ||
		result.State != kanban.ProjectInboxProcessed {
		t.Fatalf("rebound result=%+v err=%v", result, err)
	}
	if st, ok := lcStatusFor(wsB.Kanban, refRebound.ProjectID); !ok || len(wsB.Kanban.ProjectDialogSupervisorStatus()) != 1 || st.Revision != 2 {
		t.Fatalf("rebind status=%+v ok=%v all=%+v", st, ok, wsB.Kanban.ProjectDialogSupervisorStatus())
	}

	cancelB()
	lcWaitFor(t, "service cancellation stops all loops", func() bool {
		return len(wsB.Kanban.ProjectDialogSupervisorStatus()) == 0
	})
	callsBeforePending := len(agentB.snapshotCalls())
	pendingAfterCancel := lcPostDialog(t, wsB.Kanban, root.ID, refRebound, kanban.ProjectMainContextKey, "after-cancel", "取消后的待恢复消息")
	if got := lcReceiptState(t, wsB.Kanban, root.ID, pendingAfterCancel.ID); got != kanban.ProjectInboxReceived {
		t.Fatalf("post-cancel state=%s, want received", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := len(agentB.snapshotCalls()); got != callsBeforePending {
		t.Fatalf("canceled supervisor consumed while stopped: calls=%d", got)
	}

	// 3) 再次重启：只消费取消后遗留的新消息；已 consumed/processed 的不重调。
	agentC := newLCSupervisorAgent()
	ctxC, cancelC := context.WithCancel(context.Background())
	t.Cleanup(cancelC)
	wsC := lcBuildAuthorizedWorkspace(t, ctxC, shared, kanban.RouterModeRoute, agentC, grantBacklog)
	lcWaitProcessed(t, wsC.Kanban, root.ID, pendingAfterCancel)
	callsC := agentC.snapshotCalls()
	if len(callsC) != 1 || callsC[0].TurnID != "dialog:"+pendingAfterCancel.ID || callsC[0].Revision != 2 {
		t.Fatalf("restart calls=%v, want only pending message", lcTurnIDs(callsC))
	}
	for _, msg := range []kanban.ProjectDialogMessage{backlogA, backlogB, failedMsg, afterFail, reboundMsg} {
		if got := lcReceiptState(t, wsC.Kanban, root.ID, msg.ID); got != kanban.ProjectInboxProcessed && got != kanban.ProjectInboxConsumed {
			t.Fatalf("restart touched old message %s state=%s", msg.ClientMessageID, got)
		}
	}
	cancelC()
	lcWaitFor(t, "third supervisor stop", func() bool {
		return len(wsC.Kanban.ProjectDialogSupervisorStatus()) == 0
	})

	// 4) 运行中新增上下文：启动时不存在，授权由新上下文通知触发；取消时打断在途回合并全退。
	agentD := newLCSupervisorAgent()
	ctxD, cancelD := context.WithCancel(context.Background())
	t.Cleanup(cancelD)
	grantRuntime := &kanban.ProjectDialogReadGrant{
		ActorID: "lc-owner", ProjectID: "lc-proj-runtime",
		RootInstance: refBacklog.RootInstance, RootPath: projectDir,
		Capability: readCap, ExpiresAt: time.Now().Add(time.Hour),
	}
	wsD := lcBuildAuthorizedWorkspace(t, ctxD, shared, kanban.RouterModeRoute, agentD, grantRuntime)
	lcWaitFor(t, "old project unauthorized under new grant", func() bool {
		st, ok := lcStatusFor(wsD.Kanban, refBacklog.ProjectID)
		return ok && st.State == kanban.ProjectDialogDispatcherStateUnauthorized
	})
	if len(agentD.snapshotCalls()) != 0 {
		t.Fatal("runtime project dispatched before it was registered")
	}
	refRuntime := projectref.ProjectRef{
		ProjectID: "lc-proj-runtime", NodeID: "node-lc", RootID: root.ID,
		RootInstance: "ri-lc-1", Revision: 1,
	}
	if _, err := wsD.Kanban.EnsureProjectContext(ctxD, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: refRuntime, ContextKey: kanban.ProjectMainContextKey,
	}); err != nil {
		t.Fatal(err)
	}
	runtimeMsg := lcPostDialog(t, wsD.Kanban, root.ID, refRuntime, kanban.ProjectMainContextKey, "runtime", "运行中新增")
	lcWaitProcessed(t, wsD.Kanban, root.ID, runtimeMsg)
	startedRuntime := agentD.nextStarted(t)
	if startedRuntime.TurnID != "dialog:"+runtimeMsg.ID || startedRuntime.ProjectID != refRuntime.ProjectID {
		t.Fatalf("runtime started=%+v", startedRuntime)
	}

	block := make(chan struct{})
	agentD.setBlockNext(block)
	blockedMsg := lcPostDialog(t, wsD.Kanban, root.ID, refRuntime, kanban.ProjectMainContextKey, "blocked", "取消打断")
	startedBlocked := agentD.nextStarted(t)
	if startedBlocked.TurnID != "dialog:"+blockedMsg.ID {
		t.Fatalf("blocked started=%+v", startedBlocked)
	}
	cancelD()
	select {
	case <-agentD.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("service cancellation did not cancel active project dialog turn")
	}
	lcWaitFor(t, "active supervisor stop", func() bool {
		return len(wsD.Kanban.ProjectDialogSupervisorStatus()) == 0
	})
}
