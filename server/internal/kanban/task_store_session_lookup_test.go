package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 会话引用的两个集合曾经不对称：TaskRelatedSessionKeys 把 router_sessions 算进
// 「属于这个任务的会话」，而反查（TaskIDForSession）与删会话清值（ClearSessionRefs）
// 都只覆盖四条执行侧绑定。后果是用户可见的：任务的主会话被删掉、执行侧绑定被清空
// 之后，任务只剩 Router 会话这一条链接，而回合结算用它反查任务时查不到，
// ResumeBlockedWorktreeFinish 直接 return —— 被 finish_teardown_failed 挡住的收尾
// 永远续不上，用户只看到「任务已解绑」。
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

func TestTaskIDForSessionFindsTheTaskRouterSession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-lookup-router-task", "wf-lookup-router-run", workflowCommentTestGraph)
	seedRouterTaskSession(t, store, run.TaskID, "sess-router-only")

	// 执行侧绑定一条都不剩：Run/节点/活动行都没会话，主会话也没绑。
	for _, table := range []string{"workflow_runs", "workflow_node_runs", "task_activities"} {
		if _, err := store.db.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
	}
	got, err := store.TaskIDForSession(ctx, "sess-router-only")
	if err != nil {
		t.Fatalf("TaskIDForSession: %v", err)
	}
	if got != run.TaskID {
		t.Fatalf("TaskIDForSession = %q, want %s（Router 会话是任务绑定的会话之一）", got, run.TaskID)
	}
}

func TestTaskIDForSessionPrefersExecutionSessionsOverRouter(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-lookup-priority-task", "wf-lookup-priority-run", workflowCommentTestGraph)
	seedRouterTaskSession(t, store, run.TaskID, "sess-shared")
	if err := store.EnsureTaskMainSession(ctx, run.TaskID, "sess-shared"); err != nil {
		t.Fatalf("SetTaskMainSession: %v", err)
	}
	got, err := store.TaskIDForSession(ctx, "sess-shared")
	if err != nil {
		t.Fatalf("TaskIDForSession: %v", err)
	}
	if got != run.TaskID {
		t.Fatalf("TaskIDForSession = %q, want %s", got, run.TaskID)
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