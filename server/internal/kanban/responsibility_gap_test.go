package kanban

import (
	"context"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// Project Router 4b 观察与崩溃恢复（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// TestLCResponsibilityGap 用假时钟、隔离临时库与假外部只读适配器验证：
//   - 区分心跳过期、观察器失联/故障、检查点、Run 变化和明确失败；PID/空文件/
//     失联不能判成功；外部核实走低频退避；
//   - 写入后、认领后、送达后、动作后分别崩溃并重开数据库，查实际副作用次数，
//     只补缺失环节且沿用原动作号/动作编号；
//   - 配额挂起记账后崩溃只补缺失通知，不重复占额度；
//   - 补偿/预算延后保留原事件号，只重投缺失环节；
//   - 扫描未结委托和到期未处理项，按原授权范围回原会话或项目 Router，无变化
//     模型调用为零，不跨权接管。
func TestLCResponsibilityGap(t *testing.T) {
	t.Run("observation classifies signals and backs off external adapter", lcResponsibilityObserve)
	t.Run("crash after write claim deliver action resumes only missing stages", lcResponsibilityCrashRecovery)
	t.Run("quota hold crash fills missing notice without double counting", lcResponsibilityQuotaHold)
	t.Run("compensation and deferred budget preserve original action id", lcResponsibilityCompensationPaths)
	t.Run("scan routes unresolved delegations and due items to authorized owner", lcResponsibilityScanAndRoute)
	t.Run("empty scan makes zero dispatcher calls", lcResponsibilityEmptyScanNoCalls)
}

type lcGapDispatcher struct {
	routes []ProjectGapRoute
	calls  int
}

func (d *lcGapDispatcher) Dispatch(_ context.Context, route ProjectGapRoute) error {
	d.calls++
	d.routes = append(d.routes, route)
	return nil
}

func lcOpenGapStore(t *testing.T, dir string) *TaskStore {
	t.Helper()
	root := fs.NewRootInfo("root-gap", "root-gap", dir+"/root")
	return lcOpenOwnershipStore(t, dir, root)
}

func lcGapRouteByAction(routes []ProjectGapRoute, actionID string) (ProjectGapRoute, bool) {
	for _, route := range routes {
		if route.ActionID == actionID {
			return route, true
		}
	}
	return ProjectGapRoute{}, false
}

func lcResponsibilityScanAndRoute(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	store := lcOpenGapStore(t, dir+"/db-gap")
	store.now = func() time.Time { return now }
	inbox := store.ProjectInbox()
	if _, _, err := inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: "del-owner", Scope: ProjectInboxScope{RootID: "root-gap", ProjectID: "proj-gap", SessionKey: "session-original"},
		Body: "unresolved ordinary session delegation",
	}); err != nil {
		t.Fatalf("Receive owner: %v", err)
	}
	if _, _, err := inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: "del-router", Scope: ProjectInboxScope{RootID: "root-gap", ProjectID: "proj-gap"},
		Body: "no responsible session, project router verifies",
	}); err != nil {
		t.Fatalf("Receive router: %v", err)
	}
	if _, _, err := inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: "del-other", Scope: ProjectInboxScope{RootID: "root-gap", ProjectID: "proj-other", SessionKey: "session-other"},
		Body: "another project's delegation",
	}); err != nil {
		t.Fatalf("Receive other: %v", err)
	}

	recovery := store.ProjectRecovery()
	if _, err := recovery.RecordResponsibility(ctx, ProjectResponsibilityRecord{
		ActionID: "act-due-session", ActionNo: 11, RootID: "root-gap", ProjectID: "proj-gap",
		SessionKey: "session-original", Body: "due session work", DueAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("RecordResponsibility session: %v", err)
	}
	if _, err := recovery.RecordResponsibility(ctx, ProjectResponsibilityRecord{
		ActionID: "act-due-router", ActionNo: 12, RootID: "root-gap", ProjectID: "proj-gap",
		Body: "due work with no owner", DueAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("RecordResponsibility router: %v", err)
	}
	if _, err := recovery.RecordResponsibility(ctx, ProjectResponsibilityRecord{
		ActionID: "act-future", ActionNo: 13, RootID: "root-gap", ProjectID: "proj-gap",
		SessionKey: "session-original", Body: "not due yet", DueAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("RecordResponsibility future: %v", err)
	}

	rs := NewRouterStore(store.db)
	deferred, _, err := rs.InsertEvent(ctx, RouterEvent{
		RootID: "root-gap", TaskID: "task-gap", Kind: RouterEventTurnSettled,
		InstanceKey: "turn-gap", TurnID: "turn-gap",
	})
	if err != nil {
		t.Fatalf("insert deferred event: %v", err)
	}
	if ok, err := rs.ClaimEvent(ctx, deferred.ID, "worker"); err != nil || !ok {
		t.Fatalf("claim deferred event = %v/%v", ok, err)
	}
	if err := rs.deferSettlement(ctx, deferred.ID, "worker"); err != nil {
		t.Fatalf("deferSettlement: %v", err)
	}
	old := formatRouterTime(now.Add(-2 * time.Minute))
	if _, err := store.db.ExecContext(ctx, `UPDATE router_events SET updated_at = ? WHERE id = ?`, old, deferred.ID); err != nil {
		t.Fatalf("backdate deferred event: %v", err)
	}

	must(t, ensureProjectContextSchema(ctx, store.db), "context schema")
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_contexts(project_id,context_key,owner_id,node_id,root_id,root_instance,revision,task_id,session_key,created_at,updated_at) VALUES('proj-gap','task:task-gap','owner','node','root-gap','instance',1,'task-gap','session','','')`)
	must(t, err, "bind task")
	other, err := store.ScanResponsibilityGaps(ctx, now, ProjectGapFilter{RootID: "root-gap", ProjectID: "proj-other"})
	must(t, err, "other project")
	if _, ok := lcGapRouteByAction(other, deferred.ID); ok {
		t.Error("deferred settlement crossed project boundary")
	}
	dispatch := &lcGapDispatcher{}
	filter := ProjectGapFilter{RootID: "root-gap", ProjectID: "proj-gap"}
	routes, err := store.DispatchResponsibilityGaps(ctx, now, filter, dispatch)
	if err != nil {
		t.Fatalf("DispatchResponsibilityGaps: %v", err)
	}
	if len(routes) == 0 || dispatch.calls != len(routes) {
		t.Fatalf("routes=%d calls=%d, want non-empty and equal", len(routes), dispatch.calls)
	}
	owner, ok := lcGapRouteByAction(routes, "del-owner")
	if !ok || owner.DestinationKind != "session" || owner.DestinationRef != "session-original" ||
		owner.RootID != "root-gap" || owner.ProjectID != "proj-gap" {
		t.Fatalf("del-owner route = %+v ok=%v, want authorized original session", owner, ok)
	}
	routerRoute, ok := lcGapRouteByAction(routes, "del-router")
	if !ok || routerRoute.DestinationKind != "project_router" || routerRoute.RootID != "root-gap" {
		t.Fatalf("del-router route = %+v ok=%v, want project router", routerRoute, ok)
	}
	dueSession, ok := lcGapRouteByAction(routes, "act-due-session")
	if !ok || dueSession.DestinationKind != "session" || dueSession.DestinationRef != "session-original" {
		t.Fatalf("act-due-session route = %+v ok=%v", dueSession, ok)
	}
	dueRouter, ok := lcGapRouteByAction(routes, "act-due-router")
	if !ok || dueRouter.DestinationKind != "project_router" {
		t.Fatalf("act-due-router route = %+v ok=%v", dueRouter, ok)
	}
	eventRoute, ok := lcGapRouteByAction(routes, deferred.ID)
	if !ok || eventRoute.DestinationKind != "project_router" {
		t.Fatalf("deferred event route = %+v ok=%v, want project router verification", eventRoute, ok)
	}
	if _, exists := lcGapRouteByAction(routes, "act-future"); exists {
		t.Fatal("not-yet-due responsibility was dispatched")
	}
	for _, route := range routes {
		if route.DestinationRef == "session-other" || route.ActionID == "del-other" {
			t.Fatalf("cross-authority route leaked to %+v", route)
		}
	}

	// 同一状态再次扫描不得再调用模型/派发器。
	again, err := store.DispatchResponsibilityGaps(ctx, now, filter, dispatch)
	if err != nil {
		t.Fatalf("second DispatchResponsibilityGaps: %v", err)
	}
	if len(again) != 0 || dispatch.calls != len(routes) {
		t.Fatalf("second scan dispatched %d routes (calls=%d), want zero model calls", len(again), dispatch.calls)
	}
}

// lcGapNoopDispatcher 用于空库零调用断言。
type lcGapNoopDispatcher struct{ calls int }

func (d *lcGapNoopDispatcher) Dispatch(context.Context, ProjectGapRoute) error {
	d.calls++
	return errors.New("model call must not happen without gaps")
}

func lcResponsibilityEmptyScanNoCalls(t *testing.T) {
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir()+"/db-empty")
	dispatch := &lcGapNoopDispatcher{}
	routes, err := store.DispatchResponsibilityGaps(ctx, time.Now().UTC(),
		ProjectGapFilter{RootID: "root-gap", ProjectID: "proj-gap"}, dispatch)
	if err != nil || len(routes) != 0 || dispatch.calls != 0 {
		t.Fatalf("empty scan routes=%v calls=%d err=%v, want zero model calls", routes, dispatch.calls, err)
	}
}
