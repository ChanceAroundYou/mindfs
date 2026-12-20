package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/fs"
)

// S12 恢复兜底（审计 §2.6）：任务头写着 running，而底下那条直连回复没有会话可续。
// 启动对账必须自动核实「这一轮真的没了」：结算回复、记 turn_interrupted，并把
// 任务收回 waiting_user，不能让任务永远空转在 running；同时绝不误杀活着的回合
// 或还有其它活回复的任务。
//
// router_turn_recovery_test.go 已钉住「回复结算 + turn_interrupted 事件 + 幂等」；
// 本文件补三件没覆盖的事：任务头收敛、活会话守卫、活回复守卫，并且走生产启动
// 入口 RecoverOnStartupForRoot，而不是只调 settleOrphanDirectReplies。
type orphanReplyFixture struct {
	store *TaskStore
	svc   *Service
	root  fs.RootInfo
}

func newOrphanReplyFixture(t *testing.T, taskID, mainSessionKey string) *orphanReplyFixture {
	t.Helper()
	root := fs.NewRootInfo("orphan-recover", "orphan-recover", t.TempDir())
	svc := NewService(testRoots{root: root})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.CreateTask(context.Background(), Task{
		ID: taskID, RootID: root.ID, Status: StatusRunning, MainSessionKey: mainSessionKey,
	}, TaskEvent{ID: taskID + "-created", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return &orphanReplyFixture{store: store, svc: svc, root: root}
}

func (f *orphanReplyFixture) addUserMessage(t *testing.T) {
	t.Helper()
	if err := NewActivityStore(f.store.db).Insert(context.Background(), &TaskActivity{
		ID: "act-user", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeUserMessage, Author: "user", Role: RoleUser,
		Status: ActivityStatusCompleted, Body: "先查登录偶发失败的范围",
	}); err != nil {
		t.Fatalf("insert user message: %v", err)
	}
}

// addReply 插一条直连回复（runID 为空）或 Run 绑定回复。ReplyToID 指向用户留言，
// 让 turn_interrupted 的归因不依赖时间戳。
func (f *orphanReplyFixture) addReply(t *testing.T, id, runID, status string) {
	t.Helper()
	if err := NewActivityStore(f.store.db).Insert(context.Background(), &TaskActivity{
		ID: id, TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Author: "agent", Role: RoleAgent,
		Status: status, RunID: runID, SessionKey: "sess-" + id, ReplyToID: "act-user",
	}); err != nil {
		t.Fatalf("insert reply %s: %v", id, err)
	}
}

func (f *orphanReplyFixture) reply(t *testing.T, id string) *TaskActivity {
	t.Helper()
	row, err := NewActivityStore(f.store.db).Get(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("read reply %s: %v", id, err)
	}
	return row
}

func (f *orphanReplyFixture) task(t *testing.T) Task {
	t.Helper()
	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return task
}

func (f *orphanReplyFixture) interruptedEvents(t *testing.T) int {
	t.Helper()
	events, err := NewRouterStore(f.store.db).ListEventsByTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	n := 0
	for _, ev := range events {
		if ev.Kind == RouterEventTurnInterrupted {
			n++
		}
	}
	return n
}

func TestOrphanRunningTaskWithoutSessionAutoVerifiesAndConverges(t *testing.T) {
	ctx := context.Background()

	t.Run("startup recovery settles the orphan and converges the task", func(t *testing.T) {
		f := newOrphanReplyFixture(t, "task-1", "sess-orphan")
		f.addUserMessage(t)
		f.addReply(t, "act-orphan", "", ActivityStatusRunning)

		if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, fakeSessionProbe{found: false, resumable: false}); err != nil {
			t.Fatalf("RecoverOnStartupForRoot: %v", err)
		}

		reply := f.reply(t, "act-orphan")
		if reply.Status != ActivityStatusCancelled {
			t.Fatalf("orphan reply status = %q, want cancelled", reply.Status)
		}
		if reply.Summary != restartInterruptedReplySummary {
			t.Fatalf("orphan reply summary = %q, want restart summary", reply.Summary)
		}
		if task := f.task(t); task.Status != StatusWaitingUser {
			t.Fatalf("task status = %q, want waiting_user: an orphan running task must converge, not spin in running", task.Status)
		}
		if got := f.interruptedEvents(t); got != 1 {
			t.Fatalf("turn_interrupted events = %d, want 1 (Router must know the round lost its result)", got)
		}

		// 第二次启动：幂等。已结算的行不再动，任务头不被反复拨动。
		if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, fakeSessionProbe{found: false, resumable: false}); err != nil {
			t.Fatalf("second RecoverOnStartupForRoot: %v", err)
		}
		if reply := f.reply(t, "act-orphan"); reply.Status != ActivityStatusCancelled {
			t.Fatalf("reply status after second recovery = %q, want cancelled", reply.Status)
		}
		if task := f.task(t); task.Status != StatusWaitingUser {
			t.Fatalf("task status after second recovery = %q, want waiting_user", task.Status)
		}
		if got := f.interruptedEvents(t); got != 1 {
			t.Fatalf("turn_interrupted events after second recovery = %d, want still 1", got)
		}
	})

	t.Run("live session guard keeps the turn alive", func(t *testing.T) {
		f := newOrphanReplyFixture(t, "task-1", "sess-live")
		f.addUserMessage(t)
		f.addReply(t, "act-orphan", "", ActivityStatusRunning)
		f.svc.SetSessionRunningProbe(func(key string) bool { return key == "sess-live" })

		if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, fakeSessionProbe{found: false, resumable: false}); err != nil {
			t.Fatalf("RecoverOnStartupForRoot: %v", err)
		}

		if reply := f.reply(t, "act-orphan"); reply.Status != ActivityStatusRunning {
			t.Fatalf("reply status = %q, want running: a live session must not be settled by recovery", reply.Status)
		}
		if task := f.task(t); task.Status != StatusRunning {
			t.Fatalf("task status = %q, want running while the session is live", task.Status)
		}
		if got := f.interruptedEvents(t); got != 0 {
			t.Fatalf("turn_interrupted events = %d, want 0 for a live turn", got)
		}
	})

	t.Run("another live reply keeps the task running", func(t *testing.T) {
		f := newOrphanReplyFixture(t, "task-1", "")
		f.addUserMessage(t)
		f.addReply(t, "act-orphan", "", ActivityStatusRunning)
		// Run 绑定的回复不归直连孤儿路径结算；它还在，任务就不能被收回。
		f.addReply(t, "act-workflow-reply", "run-1", ActivityStatusRunning)

		if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, fakeSessionProbe{found: false, resumable: false}); err != nil {
			t.Fatalf("RecoverOnStartupForRoot: %v", err)
		}

		if reply := f.reply(t, "act-orphan"); reply.Status != ActivityStatusCancelled {
			t.Fatalf("orphan reply status = %q, want cancelled", reply.Status)
		}
		if reply := f.reply(t, "act-workflow-reply"); reply.Status != ActivityStatusRunning {
			t.Fatalf("run-bound reply status = %q, want untouched running", reply.Status)
		}
		if task := f.task(t); task.Status != StatusRunning {
			t.Fatalf("task status = %q, want running: another live reply still owns the task", task.Status)
		}
	})
}
