package kanban

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/fs"
)

// countRows 是集成断言用的最小计数帮手（只数本测试关心的表）。
func countRows(t *testing.T, svc *Service, rootID, query string, args ...any) int {
	t.Helper()
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	var n int
	if err := store.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// WP-03 启动装配集成：Service 层入口必须把「判定」与「重发」分开。
//
// 可确定：只报告原 session，不重发 prompt、不建 attempt、不动任务状态。
func TestRecoverOnStartupForRoot_DeterminableOnlyReportsSession(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID,
		Name:   "recover ok",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	rec, err := recordCommentForTest(ctx, t, store, commentFixture{ TaskID: detail.Task.ID, CommentID: "c-ok",
		RunflowNodeID: "nr-ok", SessionKey: "sess-ok", Message: "继续", Author: "user",
	})
	if err != nil {
		t.Fatalf("RecordComment: %v", err)
	}
	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: true})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if plan.ResumeSession != "sess-ok" {
		t.Fatalf("resume session=%q, want sess-ok", plan.ResumeSession)
	}
	if plan.NeedsUser {
		t.Fatal("determinable recovery must not need user")
	}
	// 证据：请求状态仍是 recorded（没被标 unknown），任务状态没被改成 waiting_user。
	got, err := getCommentForTest(ctx, store, rec.CommentID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if got.Status != ContinueRequestQueued {
		t.Fatalf("request status=%s, want recorded（不得误标 unknown）", got.Status)
	}
	after, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != StatusPending {
		t.Fatalf("task status=%s, want pending（可确定恢复不得暂停任务）", after.Status)
	}
	// 不重发：队列里只有原留言那一行。
	if n := countRows(t, svc, root.ID, `SELECT COUNT(*) FROM message_queue WHERE task_id=? AND target_kind='node'`, detail.Task.ID); n != 1 {
		t.Fatalf("queued comments=%d, want 1（不得重发）", n)
	}
}

// 终态任务的回合事实不可被启动恢复反向改写。
func TestRecoverOnStartupForRoot_UnknownDoesNotResurrectTerminalTask(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "terminal unknown recovery"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if err := store.UpdateTaskStatus(ctx, detail.Task.ID, StatusSuccess, true); err != nil {
		t.Fatalf("UpdateTaskStatus(success): %v", err)
	}
	var completedBefore string
	if err := store.db.QueryRowContext(ctx, `SELECT completed_at FROM tasks WHERE id=?`, detail.Task.ID).Scan(&completedBefore); err != nil {
		t.Fatalf("read completed_at before recovery: %v", err)
	}
	rec := commentFixture{ TaskID: detail.Task.ID, CommentID: "c-terminal-unknown",
		RunflowNodeID: "nr-terminal-unknown", SessionKey: "sess-terminal-unknown", Message: "继续", Author: "user",
	}
	if _, err := recordCommentForTest(ctx, t, store, rec); err != nil {
		t.Fatalf("RecordComment: %v", err)
	}
	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if !plan.NeedsUser {
		t.Fatal("unresumable side effect must remain explicitly visible as unknown")
	}
	request, err := getCommentForTest(ctx, store, rec.CommentID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if request.Status != CommentStatusUnknown {
		t.Fatalf("outbox status = %s, want unknown evidence preserved", request.Status)
	}
	after, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != StatusSuccess {
		t.Fatalf("task status = %s, want terminal success", after.Status)
	}
	var completedAfter string
	if err := store.db.QueryRowContext(ctx, `SELECT completed_at FROM tasks WHERE id=?`, detail.Task.ID).Scan(&completedAfter); err != nil {
		t.Fatalf("read completed_at after recovery: %v", err)
	}
	if completedAfter == "" || completedAfter != completedBefore {
		t.Fatalf("completed_at changed across recovery: before=%q after=%q", completedBefore, completedAfter)
	}
}

// 不可确定：标 unknown + 任务 needs-user，绝不自动重发、不建新 attempt。
func TestRecoverOnStartupForRoot_UnknownMarksNeedsUserWithoutReplay(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID,
		Name:   "recover unknown",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	rec, err := recordCommentForTest(ctx, t, store, commentFixture{ TaskID: detail.Task.ID, CommentID: "c-unknown",
		RunflowNodeID: "nr-unknown", SessionKey: "sess-unknown", Message: "继续", Author: "user",
	})
	if err != nil {
		t.Fatalf("RecordComment: %v", err)
	}
	// found=true 但 resumable=false：会话行在，但启动期无法证明上轮已交付。
	plan, err := svc.RecoverOnStartupForRoot(ctx, root.ID, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatalf("RecoverOnStartupForRoot: %v", err)
	}
	if !plan.NeedsUser {
		t.Fatal("undeterminable recovery must need user")
	}
	if len(plan.UnknownTaskIDs) != 1 || plan.UnknownTaskIDs[0] != rec.TaskID {
		t.Fatalf("unknown tasks=%v, want [%s]", plan.UnknownTaskIDs, rec.TaskID)
	}
	if plan.ResumeSession != "" {
		t.Fatalf("must not resume, got %q", plan.ResumeSession)
	}
	got, err := getCommentForTest(ctx, store, rec.CommentID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if got.Status != CommentStatusUnknown {
		t.Fatalf("request status=%s, want unknown", got.Status)
	}
	after, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != StatusWaitingUser {
		t.Fatalf("task status=%s, want waiting_user（unknown 要人处理）", after.Status)
	}
	// 不重发、不建 attempt：队列里还是原来那一行。
	if n := countRows(t, svc, root.ID, `SELECT COUNT(*) FROM message_queue WHERE task_id=? AND target_kind='node'`, detail.Task.ID); n != 1 {
		t.Fatalf("queued comments=%d, want 1（unknown 不得自动重发）", n)
	}
}

// ctx 取消：同步返回 ctx.Err()，不留半写状态（请求仍是 recorded）。
func TestRecoverOnStartupForRoot_CanceledContextLeavesStateUntouched(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID,
		Name:   "recover canceled",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	rec, err := recordCommentForTest(ctx, t, store, commentFixture{ TaskID: detail.Task.ID, CommentID: "c-cancel",
		RunflowNodeID: "nr-cancel", SessionKey: "sess-cancel", Message: "继续", Author: "user",
	})
	if err != nil {
		t.Fatalf("RecordComment: %v", err)
	}
	probe := fakeSessionProbe{found: true, resumable: false}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = svc.RecoverOnStartupForRoot(canceled, root.ID, probe)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
	// 取消发生在查询阶段：状态不该被改（没有半写）。
	got, err := getCommentForTest(ctx, store, rec.CommentID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if got.Status != ContinueRequestQueued {
		t.Fatalf("request status=%s, want recorded（取消不得产生半写）", got.Status)
	}
	after, err := store.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != StatusPending {
		t.Fatalf("task status=%s, want pending", after.Status)
	}
}

// multiRootProvider 让一个 Service 同时看到多个 root（生产里每账户一个 Service、
// 但 root 有多个；探针必须按 root 区分）。
type multiRootProvider map[string]fs.RootInfo

func (m multiRootProvider) GetRoot(rootID string) (fs.RootInfo, error) {
	r, ok := m[rootID]
	if !ok {
		return fs.RootInfo{}, errors.New("root not found")
	}
	return r, nil
}

func (m multiRootProvider) ListRoots() []fs.RootInfo {
	out := make([]fs.RootInfo, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	return out
}

// 探针必须按 root 传：Service 跨 root 复用，若把探针挂在 Service 上，
// 后一个 root 会覆盖前一个 —— A root 的恢复会拿 B root 的会话表判定，
// 把可续跑误判成 unknown（或反过来）。这里两个 root 用不同探针，
// 断言各自拿到自己的结论。
func TestRecoverOnStartupForRoot_ProbeIsPerRoot(t *testing.T) {
	ctx := context.Background()
	rootA := fs.NewRootInfo("rootA", "rootA", t.TempDir())
	rootB := fs.NewRootInfo("rootB", "rootB", t.TempDir())
	svc := NewService(multiRootProvider{rootA.ID: rootA, rootB.ID: rootB})

	mk := func(root fs.RootInfo, name string) (string, *TaskStore) {
		detail, err := svc.CreateTask(ctx, CreateTaskInput{
			RootID: root.ID, Name: name,
		})
		if err != nil {
			t.Fatalf("CreateTask(%s): %v", name, err)
		}
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore(%s): %v", name, err)
		}
		if _, err := recordCommentForTest(ctx, t, store, commentFixture{
			ID: "cr-" + name, TaskID: detail.Task.ID, CommentID: "c-" + name,
			RunflowNodeID: "nr-" + name, SessionKey: "sess-" + name, Message: "继续", Author: "user",
		}); err != nil {
			t.Fatalf("RecordComment(%s): %v", name, err)
		}
		return detail.Task.ID, store
	}

	taskA, storeA := mk(rootA, "a")
	taskB, storeB := mk(rootB, "b")

	// A 可确定、B 不可确定：两个 root 同时恢复，各自结论必须独立成立。
	planA, err := svc.RecoverOnStartupForRoot(ctx, rootA.ID, fakeSessionProbe{found: true, resumable: true})
	if err != nil {
		t.Fatalf("recover A: %v", err)
	}
	planB, err := svc.RecoverOnStartupForRoot(ctx, rootB.ID, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatalf("recover B: %v", err)
	}
	if planA.ResumeSession != "sess-a" || planA.NeedsUser {
		t.Fatalf("root A plan=%+v, want resume sess-a & no needs-user（不得被 B 的探针污染）", planA)
	}
	if !planB.NeedsUser || planB.ResumeSession != "" {
		t.Fatalf("root B plan=%+v, want needs-user & no resume", planB)
	}
	// 各自落库：B 的留言被标 unknown，A 的不得被 B 的探针污染。A 的节点被恢复
	// 重排后 driver 会继续推进它，留言状态还会变；这里只钉住「没被标成 unknown」
	// ——那才是这条用例真正防的串台。A 任务仍 pending，B 任务 waiting_user。
	if reqA, err := getCommentForTest(ctx, storeA, "c-a"); err == nil && reqA.Status == CommentStatusUnknown {
		t.Fatalf("A comment status=%s, want not unknown（不得被 B 的探针污染）", reqA.Status)
	}
	reqB, _ := getCommentForTest(ctx, storeB, "c-b")
	if reqB.Status != CommentStatusUnknown {
		t.Fatalf("B request status=%s, want unknown", reqB.Status)
	}
	tA, _ := storeA.GetTask(ctx, taskA)
	if tA.Status != StatusPending {
		t.Fatalf("A task status=%s, want pending", tA.Status)
	}
	tB, _ := storeB.GetTask(ctx, taskB)
	if tB.Status != StatusWaitingUser {
		t.Fatalf("B task status=%s, want waiting_user", tB.Status)
	}
}
