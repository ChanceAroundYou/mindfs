package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

// Project Router P2 任务唤醒路由隔离夹具（G-WTQ）：把切流现场与项目任务事件
// 现场接到同一隔离 TaskStore，复用 lcCutoverNewEnv、newLCTaskEventFixture 和
// 假 Agent；外部接收方只记录 deliver 回调，项目接收方只看真实模型调用与收据。
type lcWakeRouteFixture struct {
	t      *testing.T
	ctx    context.Context
	e      *lcCutoverEnv
	svc    *Service
	rs     *RouterService
	root   string
	agent  *lcTaskEventAgent
	main   ProjectContext
	binds  map[string]ProjectContext
	now    time.Time
	extern []TaskWakeBatch
}

type lcWakeClaimRow struct {
	effectID string
	side     ProjectCutoverSide
	state    ProjectCutoverClaimState
	gen      int64
	evidence string
}

type lcWakeRowStatus struct {
	status  string
	request string
}

func lcNewWakeRouteFixture(t *testing.T) *lcWakeRouteFixture {
	t.Helper()
	e := lcCutoverNewEnv(t)
	base := newLCTaskEventFixture(t, lcCutoverProjectID)
	base.root = e.root.ID
	base.ref = lcRef(e.root.ID, lcCutoverProjectID, lcCutoverInstanceID)
	base.svc.Roots = testRoots{root: e.root}
	base.svc.mu.Lock()
	if base.svc.stores == nil {
		base.svc.stores = map[string]*TaskStore{}
	}
	base.svc.stores[base.root] = e.store
	base.svc.mu.Unlock()
	rs := base.svc.RouterServiceForRoot(base.root)
	if rs == nil {
		t.Fatal("RouterServiceForRoot returned nil")
	}
	base.rs = rs
	f := &lcWakeRouteFixture{
		t: t, ctx: context.Background(), e: e, svc: base.svc, rs: rs,
		root: e.root.ID, agent: base.agent, now: time.Now().UTC(),
		binds: map[string]ProjectContext{},
	}
	if err := os.MkdirAll(e.root.RootPath, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	t.Cleanup(func() {
		if f.rs != nil {
			f.rs.Close()
		}
		_ = f.e.store.Close()
	})
	main := lcCutoverBindingVariant(e.root.ID, "", ProjectMainContextKey,
		lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 1)
	lcCutoverSeedBinding(t, e.store, main)
	f.main = main
	f.createTask(lcCutoverTaskID)
	lcCutoverSeedBinding(t, e.store, e.binding)
	f.binds[lcCutoverTaskID] = e.binding
	return f
}

func (f *lcWakeRouteFixture) createTask(id string) {
	f.t.Helper()
	_, err := f.e.store.createTask(f.ctx, Task{
		ID: id, RootID: f.root, Status: StatusPending, WorktreeRootID: f.root,
	}, TaskWakeTarget{UserID: "account", SessionKey: "chat"},
		TaskEvent{ID: "ev-" + id, TaskID: id, Type: "created"})
	if err != nil {
		f.t.Fatalf("createTask(%s): %v", id, err)
	}
}

func (f *lcWakeRouteFixture) bindTask(id string, revision int64) ProjectContext {
	f.t.Helper()
	b := lcCutoverBindingVariant(f.root, id, ProjectTaskContextKey(id),
		lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, revision)
	lcCutoverSeedBinding(f.t, f.e.store, b)
	f.binds[id] = b
	return b
}

func (f *lcWakeRouteFixture) setTaskError(id, text string) {
	f.t.Helper()
	_, err := f.e.store.db.ExecContext(f.ctx,
		`UPDATE tasks SET status = ?, last_error = ? WHERE root_id = ? AND id = ?`,
		StatusPending, text, f.root, id)
	if err != nil {
		f.t.Fatalf("set task error %s: %v", id, err)
	}
}

func (f *lcWakeRouteFixture) sweep() error {
	return f.svc.sweepTaskWake(f.ctx, f.e.store, "account", f.now,
		func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
			cp := b
			cp.Events = append([]TaskWakeEvent(nil), b.Events...)
			f.extern = append(f.extern, cp)
			return TaskWakeDelivered, nil
		})
}

func (f *lcWakeRouteFixture) sweepOK() {
	f.t.Helper()
	if err := f.sweep(); err != nil {
		f.t.Fatalf("sweepTaskWake: %v", err)
	}
}

func (f *lcWakeRouteFixture) advance(d time.Duration) {
	f.now = f.now.Add(d)
}

func (f *lcWakeRouteFixture) cutover(taskID string, gen int64, op func(*ProjectCutoverStore,
	ProjectCutoverRequest) (ProjectCutoverState, error)) ProjectCutoverState {
	f.t.Helper()
	binding, ok := f.binds[taskID]
	if !ok {
		f.t.Fatalf("task %s has no binding", taskID)
	}
	st, err := op(f.e.co(), ProjectCutoverRequest{
		RootID: f.root, TaskID: taskID, Binding: binding, ExpectedGeneration: gen,
	})
	if err != nil {
		f.t.Fatalf("cutover op on %s gen=%d: %v", taskID, gen, err)
	}
	return st
}

func (f *lcWakeRouteFixture) freeze(taskID string, gen int64) ProjectCutoverState {
	return f.cutover(taskID, gen, func(c *ProjectCutoverStore, r ProjectCutoverRequest) (ProjectCutoverState, error) {
		return c.Freeze(f.ctx, r)
	})
}

func (f *lcWakeRouteFixture) switchProject(taskID string, gen int64) ProjectCutoverState {
	return f.cutover(taskID, gen, func(c *ProjectCutoverStore, r ProjectCutoverRequest) (ProjectCutoverState, error) {
		return c.SwitchToProject(f.ctx, r)
	})
}

func (f *lcWakeRouteFixture) rollbackLegacy(taskID string, gen int64) ProjectCutoverState {
	return f.cutover(taskID, gen, func(c *ProjectCutoverStore, r ProjectCutoverRequest) (ProjectCutoverState, error) {
		return c.RollbackToLegacy(f.ctx, r)
	})
}

func (f *lcWakeRouteFixture) requestFor(taskID string) string {
	f.t.Helper()
	var req string
	err := f.e.store.db.QueryRowContext(f.ctx, `
SELECT claimed_by FROM project_wait_wakeups
WHERE source_id = ? AND claimed_by <> '' ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&req)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		f.t.Fatalf("request for %s: %v", taskID, err)
	}
	return req
}

func (f *lcWakeRouteFixture) receipt(requestID string) ProjectInboxReceipt {
	f.t.Helper()
	r, err := f.e.store.ProjectInbox().GetReceipt(f.ctx, requestID)
	if err != nil {
		f.t.Fatalf("GetReceipt(%s): %v", requestID, err)
	}
	return r
}

func (f *lcWakeRouteFixture) messages() []ProjectDialogMessage {
	f.t.Helper()
	msgs, err := f.svc.ProjectDialogMessages(f.ctx, f.root, f.main.ProjectID, ProjectMainContextKey)
	if err != nil {
		f.t.Fatalf("ProjectDialogMessages: %v", err)
	}
	return msgs
}

func (f *lcWakeRouteFixture) claims(taskID string) []lcWakeClaimRow {
	f.t.Helper()
	rows, err := f.e.store.db.QueryContext(f.ctx, `
SELECT effect_id, side, state, generation, evidence_json
FROM project_task_cutover_claims WHERE root_id = ? AND task_id = ? ORDER BY rowid`,
		f.root, taskID)
	if err != nil {
		f.t.Fatalf("claims(%s): %v", taskID, err)
	}
	defer rows.Close()
	var out []lcWakeClaimRow
	for rows.Next() {
		var r lcWakeClaimRow
		var side, state string
		if err := rows.Scan(&r.effectID, &side, &state, &r.gen, &r.evidence); err != nil {
			f.t.Fatalf("scan claim: %v", err)
		}
		r.side, r.state = ProjectCutoverSide(side), ProjectCutoverClaimState(state)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("claims rows: %v", err)
	}
	return out
}

func (f *lcWakeRouteFixture) claimFor(taskID, effectID string) (lcWakeClaimRow, bool) {
	for _, c := range f.claims(taskID) {
		if c.effectID == effectID {
			return c, true
		}
	}
	return lcWakeClaimRow{}, false
}

func (f *lcWakeRouteFixture) wakes(taskID string) []lcWakeRowStatus {
	f.t.Helper()
	rows, err := f.e.store.db.QueryContext(f.ctx, `
SELECT status, COALESCE(claimed_by, '') FROM project_wait_wakeups
WHERE source_kind = 'task_change' AND source_id = ? ORDER BY rowid`, taskID)
	if err != nil {
		f.t.Fatalf("wakes(%s): %v", taskID, err)
	}
	defer rows.Close()
	var out []lcWakeRowStatus
	for rows.Next() {
		var s lcWakeRowStatus
		if err := rows.Scan(&s.status, &s.request); err != nil {
			f.t.Fatalf("scan wake: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("wake rows: %v", err)
	}
	return out
}

func (f *lcWakeRouteFixture) process(requestID string) {
	f.t.Helper()
	cancel, done := lcStartServe(f.t, f.svc, f.rs, f.main)
	waitForCondition(f.t, func() bool {
		r, err := f.e.store.ProjectInbox().GetReceipt(f.ctx, requestID)
		return err == nil && r.State == ProjectInboxProcessed
	})
	lcStopServe(f.t, cancel, done)
}

func (f *lcWakeRouteFixture) restart() {
	f.t.Helper()
	if f.rs != nil {
		f.rs.Close()
		f.rs = nil
	}
	if err := f.e.store.Close(); err != nil {
		f.t.Fatalf("close store: %v", err)
	}
	reopened := lcOpenOwnershipStore(f.t, f.e.dir+"/db", f.e.root)
	reopened.scopeSource = historicalScopes{}
	f.e.store = reopened
	f.svc.mu.Lock()
	f.svc.stores[f.root] = reopened
	delete(f.svc.routers, f.root)
	f.svc.mu.Unlock()
	rs := f.svc.RouterServiceForRoot(f.root)
	if rs == nil {
		f.t.Fatal("RouterServiceForRoot after restart returned nil")
	}
	f.rs = rs
}
