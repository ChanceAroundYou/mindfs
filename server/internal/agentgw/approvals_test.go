package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func newApprovalStore(t *testing.T) *ApprovalStore {
	t.Helper()
	st, err := OpenApprovalStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenApprovalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestApprovalStoreLifecycleAndExpiry 钉住状态机的唯一合法迁移：
// pending→approved→executed、pending→rejected、重复 decide 拒绝、过期拒绝执行。
func TestApprovalStoreLifecycleAndExpiry(t *testing.T) {
	ctx := context.Background()
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/sessions/sess1" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "home", URL: node.URL}} },
	}))

	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if a.Status != ApprovalPending {
		t.Fatalf("new status = %q, want pending", a.Status)
	}
	if len(a.ID) < 5 || a.ID[:5] != "appr_" {
		t.Fatalf("id = %q, want appr_ prefix", a.ID)
	}

	approved, err := st.Decide(ctx, "", a.ID, true, "looks good", "browser")
	if err != nil {
		t.Fatalf("Decide approve: %v", err)
	}
	if approved.Status != ApprovalApproved {
		t.Fatalf("after approve status = %q, want approved", approved.Status)
	}
	if approved.DecidedBy != "browser" || approved.DecidedAt == nil {
		t.Fatalf("decide metadata not recorded: %+v", approved)
	}

	executed, err := st.ExecuteApproved(ctx, "", a.ID)
	if err != nil {
		t.Fatalf("ExecuteApproved: %v", err)
	}
	if executed.Status != ApprovalExecuted || executed.ExecutionStatus != http.StatusOK {
		t.Fatalf("after execute = %+v, want executed/200", executed)
	}

	// 重复 decide：状态已非 pending。
	if _, err := st.Decide(ctx, "", a.ID, false, "", "browser"); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("re-decide err = %v, want ErrApprovalAlreadyDecided", err)
	}

	// pending → rejected。
	b, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create b: %v", err)
	}
	rejected, err := st.Decide(ctx, "", b.ID, false, "no", "browser")
	if err != nil {
		t.Fatalf("Decide reject: %v", err)
	}
	if rejected.Status != ApprovalRejected {
		t.Fatalf("after reject status = %q, want rejected", rejected.Status)
	}

	// 过期行 decide → ErrApprovalExpired，并拒绝执行。
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return t0 }
	c, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create c: %v", err)
	}
	st.now = func() time.Time { return t0.Add(2 * time.Hour) }
	if _, err := st.Decide(ctx, "", c.ID, true, "", "browser"); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("expired decide err = %v, want ErrApprovalExpired", err)
	}
	got, err := st.Get(ctx, "", c.ID)
	if err != nil {
		t.Fatalf("Get expired: %v", err)
	}
	if got.Status != ApprovalExpired {
		t.Fatalf("expired row status = %q, want expired", got.Status)
	}
}

func TestApprovalCreateIsIdempotentByDecisionID(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	in := ApprovalRequest{
		OriginRootID: "root-1", OriginTaskID: "task-1", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess-1"}, DecisionID: "decision-1", TTL: time.Hour,
	}
	first, err := st.Create(ctx, in)
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	second, err := st.Create(ctx, in)
	if err != nil {
		t.Fatalf("second Create: %v", err)
	}
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("replayed decision IDs = %q/%q, want identical non-empty", first.ID, second.ID)
	}
	rows, err := st.List(ctx, ApprovalListOptions{UserID: "", RootID: "root-1"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("approval rows = %d, want 1", len(rows))
	}
}

// TestApprovalExecutorWorkflowCASConflict 钉住 Review Focus #5：草稿 revision 在批准前
// 发生变化 → ErrPreconditionFailed、行 failed、不再触发发布（新草稿不被覆盖）。
func TestApprovalExecutorWorkflowCASConflict(t *testing.T) {
	ctx := context.Background()
	published := 0
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workflows/wf1/snapshot":
			_ = json.NewEncoder(w).Encode(map[string]any{"draft": map[string]any{"revision": "r2"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workflows/wf1/publish":
			published++
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cp.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{PrimaryURL: cp.URL}))

	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode:   "home",
		ActionKind:   "workflow.publish_project",
		Payload:      map[string]any{"workflow_id": "wf1", "scope": "project"},
		Precondition: map[string]any{"workflow_id": "wf1", "scope": "project", "base_draft_revision": "r1"},
		TTL:          time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("ExecuteApproved err = %v, want ErrPreconditionFailed", err)
	}
	if got.Status != ApprovalFailed {
		t.Fatalf("status = %q, want failed", got.Status)
	}
	if published != 0 {
		t.Fatalf("publish ran %d times, must not run on CAS conflict", published)
	}
}

// TestApprovalExecutorCrossNodeSessionDelete 钉住跨节点延迟执行：批准前不触达目标，
// 批准后经 Router.DoNode 恰好一次打到 target_node。
func TestApprovalExecutorCrossNodeSessionDelete(t *testing.T) {
	ctx := context.Background()
	var calls []string
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))

	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", TargetNode: "pc-wsl", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess9"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.ExecuteApproved(ctx, "", a.ID); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("execute before approve err = %v, want ErrApprovalAlreadyDecided", err)
	}
	if len(calls) != 0 {
		t.Fatalf("target hit before approve: %v", calls)
	}

	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if err != nil {
		t.Fatalf("ExecuteApproved: %v", err)
	}
	if got.Status != ApprovalExecuted {
		t.Fatalf("status = %q, want executed", got.Status)
	}
	if len(calls) != 1 || calls[0] != "DELETE /api/sessions/sess9" {
		t.Fatalf("target calls = %v, want one DELETE /api/sessions/sess9", calls)
	}
}

// TestApprovalExecutorTaskCancel 钉住 escalate 回退路径可达的 task.cancel：
// 批准后执行器必须 POST /api/tasks/{id}/cancel，并带上 root_id 与审批原因；
// 任务 id 优先取 payload.task_id，缺省回退 OriginTaskID。
func TestApprovalExecutorTaskCancel(t *testing.T) {
	ctx := context.Background()
	var calls []string
	var gotBody map[string]any
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))
	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", OriginTaskID: "task_9", OriginRootID: "mindfs", TargetNode: "pc-wsl",
		ActionKind: "task.cancel", Reason: "stop it", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if err != nil {
		t.Fatalf("ExecuteApproved: %v", err)
	}
	if got.Status != ApprovalExecuted {
		t.Fatalf("status = %q, want executed", got.Status)
	}
	if len(calls) != 1 || calls[0] != "POST /api/tasks/task_9/cancel" {
		t.Fatalf("target calls = %v, want one POST /api/tasks/task_9/cancel", calls)
	}
	if gotBody["root_id"] != "mindfs" || gotBody["reason"] != "stop it" {
		t.Fatalf("cancel body = %v, want root_id=mindfs reason=stop it", gotBody)
	}
}

// TestApprovalExecutorRejectsUnknownActionKind 钉住 fail-closed：未知 action_kind
// 不触达任何目标，直接 failed + ErrUnsupportedActionKind。
func TestApprovalExecutorRejectsUnknownActionKind(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{PrimaryURL: "http://controller.invalid"}))

	a, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "bogus.action", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if !errors.Is(err, ErrUnsupportedActionKind) {
		t.Fatalf("ExecuteApproved err = %v, want ErrUnsupportedActionKind", err)
	}
	if got.Status != ApprovalFailed {
		t.Fatalf("status = %q, want failed", got.Status)
	}
}

// TestApprovalExecutorSessionMaintenanceAndWorktreeTeardown 钉住 Router 受保护动作
// 批准后由审批账本唯一执行，并且目标路径/请求体与真实 HTTP 入口一致。
func TestApprovalExecutorSessionMaintenanceAndWorktreeTeardown(t *testing.T) {
	ctx := context.Background()
	var calls []string
	var bodies []map[string]any
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		w.WriteHeader(http.StatusOK)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))

	for _, tc := range []struct {
		name       string
		actionKind string
		payload    map[string]any
		wantPath   string
	}{
		{"purge", "session.maintenance.purge_empty", map[string]any{"session_key": "s1"}, "POST /api/sessions/s1/maintenance/purge?root=root-1"},
		{"rescue", "session.maintenance.rescue", map[string]any{"session_key": "s1"}, "POST /api/sessions/s1/maintenance/rescue?root=root-1"},
		{"restore", "session.maintenance.restore", map[string]any{"session_key": "s1"}, "POST /api/sessions/s1/maintenance/restore?root=root-1"},
		{"teardown", "task.worktree.teardown", map[string]any{"task_id": "task-1"}, "POST /api/tasks/task-1/finish-worktree?root=root-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, bodies = nil, nil
			a, err := st.Create(ctx, ApprovalRequest{
				OriginNode: "pc-wsl", TargetNode: "pc-wsl", OriginTaskID: "task-1",
				OriginRootID: "root-1", TargetRootID: "root-1",
				ActionKind: tc.actionKind, Payload: tc.payload, TTL: time.Hour,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
				t.Fatalf("Decide: %v", err)
			}
			got, err := st.ExecuteApproved(ctx, "", a.ID)
			if err != nil {
				t.Fatalf("ExecuteApproved: %v", err)
			}
			if got.Status != ApprovalExecuted {
				t.Fatalf("status = %q, want executed", got.Status)
			}
			if len(calls) != 1 || calls[0] != tc.wantPath {
				t.Fatalf("calls = %v, want [%s]", calls, tc.wantPath)
			}
			if tc.actionKind == "task.worktree.teardown" && (bodies[0]["root_id"] != "root-1") {
				t.Fatalf("teardown body = %v, want root_id=root-1", bodies[0])
			}
		})
	}
}

// TestApprovalStoreLazyExpiryOnCreate 钉住惰性清理：新建时把同账户过期 pending 行
// 置 expired（直接读库，绕开 Get/List 自身的惰性过期）。
func TestApprovalStoreLazyExpiryOnCreate(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	t0 := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return t0 }

	a, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create a: %v", err)
	}

	st.now = func() time.Time { return t0.Add(2 * time.Hour) }
	if _, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour}); err != nil {
		t.Fatalf("Create b: %v", err)
	}

	var status string
	if err := st.db.QueryRow(`SELECT status FROM action_approvals WHERE id = ?`, a.ID).Scan(&status); err != nil {
		t.Fatalf("query: %v", err)
	}
	if status != string(ApprovalExpired) {
		t.Fatalf("expired row status = %q, want expired", status)
	}
}

// TestApprovalWaitReturnsOnCancel 钉住 Wait 在行进入终态时立即唤醒。
func TestApprovalWaitReturnsOnCancel(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	a, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = st.Cancel(context.Background(), "", a.ID)
	}()
	got, err := st.Wait(ctx, "", a.ID)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got.Status != ApprovalCancelled {
		t.Fatalf("status = %q, want cancelled", got.Status)
	}
}

// TestApprovalWaitTimeout 钉住 ctx 到期仍未终态时返回当前行 + ErrApprovalWaitTimeout。
func TestApprovalWaitTimeout(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	a, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	got, err := st.Wait(cctx, "", a.ID)
	if !errors.Is(err, ErrApprovalWaitTimeout) {
		t.Fatalf("Wait err = %v, want ErrApprovalWaitTimeout", err)
	}
	if got.ID != a.ID || got.Status != ApprovalPending {
		t.Fatalf("timed-out row = %+v, want pending", got)
	}
}

// TestApprovalStoreDecideOnLazilyExpiredRowReturnsExpired 钉住 410 语义：
// 行已被 Get/List 惰性标成 expired 后，decide 仍必须返回 ErrApprovalExpired，
// 不能退化成 ErrApprovalAlreadyDecided（浏览器会拿到 409 而不是 410）。
func TestApprovalStoreDecideOnLazilyExpiredRowReturnsExpired(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return t0 }
	a, err := st.Create(ctx, ApprovalRequest{OriginNode: "home", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	st.now = func() time.Time { return t0.Add(2 * time.Hour) }
	if got, err := st.Get(ctx, "", a.ID); err != nil || got.Status != ApprovalExpired {
		t.Fatalf("Get = %+v, %v; want expired", got, err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("decide lazily-expired row err = %v, want ErrApprovalExpired", err)
	}
}
