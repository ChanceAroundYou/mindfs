package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 会话引用的两个集合曾经不对称：TaskRelatedSessionKeys 把 router_sessions 算进
// 「属于这个任务的会话」，而删会话清值（ClearSessionRefs）只覆盖四条执行侧绑定。
// 后果是用户可见的：任务的主会话被删掉、执行侧绑定被清空之后，任务只剩 Router
// 会话这一条链接，而回合结算用它反查任务时查不到，ResumeBlockedWorktreeFinish
// 直接 return —— 被 finish_teardown_failed 挡住的收尾永远续不上，用户只看到
// 「任务已解绑」。
//
// widen 只开在续跑那一处（TaskIDForSessionOrRouter）：TaskIDForSession 的语义是
// 「这个会话在替任务执行」，Router 会话是调度者，不能算进去（理由见
// TaskRuntimeSessionKeys 的注释）。
func seedRouterTaskSession(t *testing.T, store *TaskStore, taskID, sessionKey string) {
	t.Helper()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(context.Background(),
		`INSERT INTO router_sessions (scope, owner_id, root_id, session_key, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(RouterScopeTask), taskID, store.root.ID, sessionKey, "idle", stamp, stamp); err != nil {
		t.Fatalf("seed router session %q: %v", sessionKey, err)
	}
}

func routerSessionKey(t *testing.T, store *TaskStore, taskID string) string {
	t.Helper()
	var key string
	err := store.db.QueryRowContext(context.Background(),
		`SELECT session_key FROM router_sessions WHERE scope = ? AND owner_id = ? LIMIT 1`,
		string(RouterScopeTask), taskID).Scan(&key)
	if err != nil {
		t.Fatalf("read router session binding: %v", err)
	}
	return key
}

// 窄反查必须继续查不到 Router 会话：BeginOutOfBandSessionTurn 与 SettleSessionTurn
// 把「反查到任务」当成「这个会话在替任务干活」，Router 会话算进去会让调度者自己的
// 回合把任务翻成 running / 又排一次 Router 决策。
func TestTaskIDForSessionDoesNotCountRouterSessions(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-lookup-narrow-task", "wf-lookup-narrow-run", workflowCommentTestGraph)
	seedRouterTaskSession(t, store, run.TaskID, "sess-router-only")

	got, err := store.TaskIDForSession(ctx, "sess-router-only")
	if err != nil {
		t.Fatalf("TaskIDForSession: %v", err)
	}
	if got != "" {
		t.Fatalf("TaskIDForSession = %q, want empty（Router 会话是调度者，不是执行会话）", got)
	}

	// 同一个 key 上续跑那一处要能反查到任务。
	got, err = store.TaskIDForSessionOrRouter(ctx, "sess-router-only")
	if err != nil {
		t.Fatalf("TaskIDForSessionOrRouter: %v", err)
	}
	if got != run.TaskID {
		t.Fatalf("TaskIDForSessionOrRouter = %q, want %s", got, run.TaskID)
	}
}

// 执行侧绑定优先于 Router 绑定：同一个会话 key 在两个任务上各有一条绑定时，
// 续跑必须认执行侧那一条。两条绑定落在同一个任务上时这个断言是空的（怎么排都
// 过），所以这里用两个任务。
func TestTaskIDForSessionOrRouterPrefersExecutionBindingOverRouter(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-lookup-exec-task", "wf-lookup-exec-run", workflowCommentTestGraph)
	// Router 侧：本任务只绑了会话，没有执行侧绑定。
	seedRouterTaskSession(t, store, run.TaskID, "sess-shared")
	// 执行侧：另一个任务把同一个 key 当活动会话。
	other := "task-execution-owner"
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.CreateTask(ctx, Task{ID: other, RootID: store.root.ID, Status: StatusPending},
		TaskEvent{ID: other + "-event", TaskID: other, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO task_activities (id, task_id, session_key, created_at) VALUES (?, ?, ?, ?)`,
		"act-shared", other, "sess-shared", stamp); err != nil {
		t.Fatalf("seed activity: %v", err)
	}

	got, err := store.TaskIDForSessionOrRouter(ctx, "sess-shared")
	if err != nil {
		t.Fatalf("TaskIDForSessionOrRouter: %v", err)
	}
	if got != other {
		t.Fatalf("TaskIDForSessionOrRouter = %q, want the execution-side owner %q（Router 绑定排在最后）", got, other)
	}
}

// 删会话时的清值必须和汇总用同一个集合：留一条指向已删会话的 Router 绑定，
// Router 下一次会照着它去复用一个已经不存在的会话。
func TestClearSessionRefsClearsTheRouterBinding(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-clear-router-task", "wf-clear-router-run", workflowCommentTestGraph)
	seedRouterTaskSession(t, store, run.TaskID, "sess-deleted")

	if err := store.ClearSessionRefs(ctx, run.TaskID, "sess-deleted"); err != nil {
		t.Fatalf("ClearSessionRefs: %v", err)
	}
	if key := routerSessionKey(t, store, run.TaskID); strings.TrimSpace(key) != "" {
		t.Fatalf("router session binding = %q, want cleared", key)
	}
	keys, err := store.TaskRelatedSessionKeys(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("TaskRelatedSessionKeys: %v", err)
	}
	for _, key := range keys {
		if key == "sess-deleted" {
			t.Fatalf("TaskRelatedSessionKeys = %v, want the deleted session gone", keys)
		}
	}
}
