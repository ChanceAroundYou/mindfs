package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 第十二批（G-WTQ）：项目主对话到实际单动作工具的隔离验证。
// 只在本机临时库与假 Agent 上验收，不切换生产调度、不启用线上入口。

type lcDialogActionAgent struct {
	mu   sync.Mutex
	run  func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error)
	seen []lcDialogActionSeen
}

type lcDialogActionSeen struct {
	tools []string
}

func (a *lcDialogActionAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
	}
	a.seen = append(a.seen, lcDialogActionSeen{tools: names})
	run := a.run
	a.mu.Unlock()
	if run != nil {
		return run(ctx, req)
	}
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
}

func (a *lcDialogActionAgent) CloseRouterSession(context.Context, string, string) error { return nil }

type lcDialogActionFixture struct {
	svc    *Service
	rs     *RouterService
	rootID string
	ref    projectref.ProjectRef
	store  *TaskStore
	agent  *lcDialogActionAgent
	tasks  map[string]string
	binds  map[string]ProjectContext
}

func newLCDialogActionFixture(t *testing.T, projectID string, run func(context.Context, RouterAgentRequest) (RouterAgentResult, error)) *lcDialogActionFixture {
	t.Helper()
	f := nativeDialogFixture(t, projectID, run)
	historicalRouteFixture(t, f.store)
	return f
}
func nativeDialogFixture(t *testing.T, projectID string, run func(context.Context, RouterAgentRequest) (RouterAgentResult, error)) *lcDialogActionFixture {
	t.Helper()
	agent := &lcDialogActionAgent{run: run}
	svc, rs, rootID := newLCService(t, agent)
	fx := &lcDialogActionFixture{
		svc: svc, rs: rs, rootID: rootID, agent: agent,
		ref: lcRef(rootID, projectID, "ri-dialog-action"), tasks: map[string]string{},
		binds: map[string]ProjectContext{},
	}
	fx.store = rs.taskStore()
	if fx.store == nil {
		t.Fatal("task store unavailable")
	}
	ctx := context.Background()
	main, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
		RootID: rootID, Ref: fx.ref, ContextKey: ProjectMainContextKey,
	})
	if err != nil {
		t.Fatalf("ensure main context: %v", err)
	}
	fx.binds["main"] = main
	for _, label := range []string{"task-a", "task-b"} {
		taskID := "task-" + label
		if _, err := fx.store.CreateTask(ctx, Task{ID: taskID, RootID: rootID, Status: StatusPending}, TaskEvent{
			ID: "evt-" + taskID, TaskID: taskID, Type: "lc_dialog_action_fixture", CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("create %s: %v", label, err)
		}
		binding, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: rootID, Ref: fx.ref, ContextKey: ProjectTaskContextKey(taskID),
			OwnerID: ProjectMainContextKey, TaskID: taskID,
		})
		if err != nil {
			t.Fatalf("ensure task context %s: %v", label, err)
		}
		fx.tasks[label] = taskID
		fx.binds[label] = binding
	}
	return fx
}

func (f *lcDialogActionFixture) switchTaskToProject(t *testing.T, label string) ProjectCutoverState {
	t.Helper()
	ctx := context.Background()
	co := f.store.ProjectCutover()
	taskID, binding := f.tasks[label], f.binds[label]
	if _, err := co.Freeze(ctx, ProjectCutoverRequest{
		RootID: f.rootID, TaskID: taskID, Binding: binding, ExpectedGeneration: 0,
	}); err != nil {
		t.Fatalf("freeze %s: %v", label, err)
	}
	state, err := co.SwitchToProject(ctx, ProjectCutoverRequest{
		RootID: f.rootID, TaskID: taskID, Binding: binding, ExpectedGeneration: 1,
	})
	if err != nil {
		t.Fatalf("switch %s: %v", label, err)
	}
	if state.Owner != ProjectCutoverSideProject || state.Generation != 2 {
		t.Fatalf("switched state = %+v", state)
	}
	return state
}

func (f *lcDialogActionFixture) registerPilot(t *testing.T, label string, generation int64) *ProjectDialogActionPilot {
	t.Helper()
	pilot := &ProjectDialogActionPilot{
		ActorID: "operator-dialog-pilot", RootID: f.rootID, ProjectID: f.ref.ProjectID,
		RootInstance: f.ref.RootInstance, TaskID: f.tasks[label],
		BindingRevision: f.ref.Revision, CutoverGeneration: generation,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	if err := f.svc.SetProjectDialogActionPilot(pilot); err != nil {
		t.Fatalf("set dialog action pilot: %v", err)
	}
	t.Cleanup(func() { _ = f.svc.SetProjectDialogActionPilot(nil) })
	return pilot
}

func (f *lcDialogActionFixture) postMessage(t *testing.T, clientID, body string) ProjectDialogMessage {
	t.Helper()
	in := lcDeltaUser(body, clientID, "reply-"+clientID, "main")
	in.RootID, in.Ref = f.rootID, f.ref
	msg, _, err := f.svc.PostProjectDialogMessage(context.Background(), in)
	if err != nil {
		t.Fatalf("post %s: %v", clientID, err)
	}
	return msg
}

func (f *lcDialogActionFixture) serveProjectDialog(t *testing.T, msg ProjectDialogMessage) {
	t.Helper()
	ctx := context.Background()
	binding, ok, err := f.svc.ResolveProjectContext(ctx, f.rootID, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("resolve main binding ok=%t err=%v", ok, err)
	}
	life, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- f.rs.ServeProjectDialog(life, binding) }()
	stopped := false
	defer func() {
		if stopped {
			return
		}
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}()
	// One turn can now run several SQLite-backed actions. Wait for the
	// actual receipt even under -race and surface early dispatcher failures.
	wait, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for {
		r, err := f.store.ProjectInbox().GetReceipt(wait, projectDialogInboxRequestID(msg.ID))
		if err == nil && r.State == ProjectInboxProcessed {
			break
		}
		select {
		case err := <-done:
			stopped = true
			cancel()
			t.Fatalf("dispatcher exited before processing %s: %v", msg.ID, err)
		case <-wait.Done():
			t.Fatalf("message %s not processed: state=%s err=%v", msg.ID, r.State, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		stopped = true
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("dispatcher stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not stop")
	}
}

func (f *lcDialogActionFixture) postAndServe(t *testing.T, clientID, body string) ProjectDialogMessage {
	t.Helper()
	msg := f.postMessage(t, clientID, body)
	f.serveProjectDialog(t, msg)
	return msg
}

func (f *lcDialogActionFixture) dialogActionID(msgID string, seq int) string {
	return DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
		RootID: f.rootID, ProjectID: f.ref.ProjectID, ContextKey: ProjectMainContextKey,
		DecisionID: "dialog:" + msgID + ":action:" + strconv.Itoa(seq), ActionSeq: seq,
	})
}

func (f *lcDialogActionFixture) authorizeDialogAction(ctx context.Context, msgID string, seq int) (string, error) {
	actionID := f.dialogActionID(msgID, seq)
	err := NewProjectOwnership(f.store, f.ref.NodeID, nil).RecordAuthorizedAction(ctx, f.ref, ProjectAuthorizedAction{
		ActionID: actionID, Scope: projectActionScopeStartWorkflow,
	})
	return actionID, err
}

func (f *lcDialogActionFixture) mustAuthorizeDialogAction(t *testing.T, msgID string, seq int) string {
	t.Helper()
	actionID, err := f.authorizeDialogAction(context.Background(), msgID, seq)
	if err != nil {
		t.Fatalf("record authorized action: %v", err)
	}
	return actionID
}

func (f *lcDialogActionFixture) mainBinding(t *testing.T) ProjectContext {
	t.Helper()
	main, ok, err := f.svc.ResolveProjectContext(context.Background(), f.rootID, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("resolve main context ok=%t err=%v", ok, err)
	}
	return main
}

type lcDialogActionSnapshot struct {
	Decisions      int
	Authorized     int
	Responsibility int
	Runflows       int
}

func (f *lcDialogActionFixture) actionState(ctx context.Context) (lcDialogActionSnapshot, error) {
	var snap lcDialogActionSnapshot
	targets := []struct {
		table string
		dest  *int
	}{
		{"project_decisions", &snap.Decisions},
		{"project_authorized_actions", &snap.Authorized},
		{"project_responsibility_records", &snap.Responsibility},
		{"runflows", &snap.Runflows},
	}
	for _, target := range targets {
		var exists int
		if err := f.store.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", target.table).Scan(&exists); err != nil {
			return lcDialogActionSnapshot{}, fmt.Errorf("check table %s: %w", target.table, err)
		}
		if exists == 0 {
			continue
		}
		if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+target.table).Scan(target.dest); err != nil {
			return lcDialogActionSnapshot{}, fmt.Errorf("count %s: %w", target.table, err)
		}
	}
	return snap, nil
}

func (f *lcDialogActionFixture) mustActionState(t *testing.T) lcDialogActionSnapshot {
	t.Helper()
	snap, err := f.actionState(context.Background())
	if err != nil {
		t.Fatalf("snapshot action state: %v", err)
	}
	return snap
}

func (f *lcDialogActionFixture) toolSeenCount() int {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	count := 0
	for _, seen := range f.agent.seen {
		for _, got := range seen.tools {
			if got == projectActionToolName {
				count++
				break
			}
		}
	}
	return count
}

func (f *lcDialogActionFixture) sawTool() bool { return f.toolSeenCount() > 0 }

func lcDecodeActionToolReply(t *testing.T, raw string) lcActionToolReply {
	t.Helper()
	var reply lcActionToolReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatalf("decode tool reply %q: %v", raw, err)
	}
	return reply
}
