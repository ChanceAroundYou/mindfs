package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCProjectDialogDispatch(t *testing.T) {
	f := newLCConsumeFixture(t, "proj_dispatch", false)
	ctx := t.Context()
	first := lcDeltaUser("第一条", "a", "ra", "main")
	first.Ref, first.RootID = f.ref, f.root
	client, disconnect := context.WithCancel(ctx)
	a, created, err := f.svc.PostProjectDialogMessage(client, first)
	disconnect()
	if err != nil || !created {
		t.Fatalf("post=%t err=%v", created, err)
	}
	b := f.post(t, lcDeltaUser("第二条", "b", "rb", "main"))
	unknown := f.post(t, lcDeltaUser("上轮结果待核实", "c", "rc", "main"))
	f.agent.setFail(errors.New("lost connection"))
	if _, err := f.svc.RunProjectDialogTurn(ctx, unknown, 0); err == nil {
		t.Fatal("expected failed turn")
	}
	f.agent.setFail(nil)
	f.post(t, lcDeltaEvent("事件不触发模型", "e", "re", "worker", "other"))
	other := first
	other.Ref.ProjectID = "other"
	otherMsg, _, err := f.svc.PostProjectDialogMessage(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	// 关闭原 Router 和 SQLite 连接。新服务只拿到同一根目录和项目身份。
	f.rs.Close()
	if err := f.store(t).Close(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(f.svc.Roots)
	svc.SetRouterConfig(f.svc.RouterConfig())
	svc.SetRouterAgent(f.agent)
	f.svc = svc
	rs := svc.RouterServiceForRoot(f.root)
	t.Cleanup(rs.Close)
	store := f.store(t)
	t.Cleanup(func() { store.Close() })
	binding, ok, err := svc.ResolveProjectContext(ctx, f.root, f.ref.ProjectID, ProjectMainContextKey)
	if !ok || err != nil {
		t.Fatalf("binding=%t err=%v", ok, err)
	}
	observed := make(chan string, 8)
	f.agent.inspect = func(c context.Context, _ RouterAgentRequest) {
		turn, _ := ProjectContextTurnFromContext(c)
		observed <- turn.TurnID
	}
	life, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- rs.ServeProjectDialog(life, binding) }()
	defer stop()
	expect := func(msg ProjectDialogMessage) {
		t.Helper()
		select {
		case id := <-observed:
			if id != "dialog:"+msg.ID {
				t.Fatalf("got %s want %s", id, msg.ID)
			}
		case err := <-done:
			t.Fatalf("dispatcher stopped: %v", err)
		case <-time.After(4 * time.Second):
			t.Fatalf("not delivered %s", msg.ID)
		}
		waitForCondition(t, func() bool { return f.getReceipt(t, ctx, msg.ID).State == ProjectInboxProcessed })
	}
	expect(a)
	expect(b)
	if err := rs.ServeProjectDialog(life, binding); !errors.Is(err, ErrProjectDialogDispatcherActive) {
		t.Fatalf("second dispatcher: %v", err)
	}
	replay, queued := f.postInput(t, first)
	if queued || replay.ID != a.ID {
		t.Fatal("replay queued")
	}
	r := f.getReceipt(t, ctx, a.ID)
	reply, err := svc.ProjectDialogResult(ctx, binding, replay.ID)
	if err != nil || reply.State != ProjectInboxProcessed || reply.ReplyID != r.ProcessEvidence ||
		reply.MessageID != a.ID || reply.Body != "reply:"+a.ContextKey {
		t.Fatalf("replay evidence=%+v err=%v", reply, err)
	}
	uncertain, err := svc.ProjectDialogResult(ctx, binding, unknown.ID)
	if err != nil || uncertain.State != ProjectInboxConsumed || uncertain.Body != "" || uncertain.ReplyID != "" {
		t.Fatalf("unconfirmed answer=%+v err=%v", uncertain, err)
	}
	next := f.post(t, lcDeltaUser("唤醒", "d", "rd", "main"))
	expect(next)
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stop=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not stop")
	}
	if f.agent.calls.Load() != 4 || f.getReceipt(t, ctx, otherMsg.ID).State != ProjectInboxReceived || f.getReceipt(t, ctx, unknown.ID).State != ProjectInboxConsumed {
		t.Fatalf("unexpected calls=%d", f.agent.calls.Load())
	}
	if pending := lcConsumePending(t, f, ctx); len(pending) != 1 || pending[0].MessageID != unknown.ID {
		t.Fatalf("pending=%v", pending)
	}
}

func TestLCProjectDialogStaleDispatch(t *testing.T) {
	f := newLCConsumeFixture(t, "proj_stale_dispatch", false)
	ctx := t.Context()
	msg := f.post(t, lcDeltaUser("不应回写旧绑定", "a", "ra", "main"))
	newer := f.ref
	newer.Revision++
	if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.root, Ref: newer, ContextKey: msg.ContextKey}); err != nil {
		t.Fatal(err)
	}
	_, err := f.rs.RunProjectContextTurn(ctx, ProjectContextRunInput{RootID: f.root, Ref: f.ref, OwnerID: msg.OwnerID, ContextKey: msg.ContextKey, TurnID: "dialog:" + msg.ID, dialog: &msg})
	got, _, readErr := f.svc.ResolveProjectContext(ctx, f.root, msg.ProjectID, msg.ContextKey)
	if !errors.Is(err, ErrProjectInboxTargetMismatch) || readErr != nil || got.Ref != newer || f.agent.calls.Load() != 0 {
		t.Fatalf("stale request changed binding: %v ref=%v calls=%d", err, got.Ref, f.agent.calls.Load())
	}
}

func TestLCProjectDialogDispatchRebind(t *testing.T) {
	f := newLCConsumeFixture(t, "proj_dispatch_rebind", false)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	binding, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.root, Ref: f.ref, ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.rs.ServeProjectDialog(ctx, binding) }()
	waitForCondition(t, func() bool {
		f.svc.mu.Lock()
		defer f.svc.mu.Unlock()
		return len(f.svc.dialogWake) == 1
	})
	newer := f.ref
	newer.Revision++
	if _, err := f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.root, Ref: newer, ContextKey: binding.ContextKey}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrProjectInboxTargetMismatch) {
		t.Fatalf("old dispatcher exit: %v", err)
	}
	in := lcDeltaUser("新绑定的消息", "a", "ra", "main")
	in.RootID, in.Ref = f.root, newer
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if r := f.getReceipt(t, t.Context(), msg.ID); r.State != ProjectInboxReceived || f.agent.calls.Load() != 0 {
		t.Fatalf("new binding consumed by stale loop: %+v", r)
	}
}
