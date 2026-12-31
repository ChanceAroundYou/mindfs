package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Project Router 第十三批（G-WTQ）：本机单任务试点的只读预检隔离验收。
// 复用 lcNewWakeRouteFixture 的切流现场，只验证 ProjectPilotPreflight 返回
// 结构化事实：当前方、代次、冻结、未决认领、主对话同代绑定、显式试点存在
// 与不可用原因；未绑定与丢绑定分开报告。预检不开启试点，前后不得新增
// 回合、认领、动作或委托，也不因工具可见而授予任何动作权限。

type lcPreflightSnapshot struct {
	Messages       int
	Claims         int
	Cutover        int
	Decisions      int
	Authorized     int
	Responsibility int
	Dispatches     int
	Runflows       int
}

func lcPreflightState(t *testing.T, f *lcWakeRouteFixture) lcPreflightSnapshot {
	t.Helper()
	ctx := context.Background()
	var snap lcPreflightSnapshot
	targets := []struct {
		table string
		dest  *int
	}{
		{"project_dialog_messages", &snap.Messages},
		{"project_task_cutover_claims", &snap.Claims},
		{"project_task_cutover", &snap.Cutover},
		{"project_decisions", &snap.Decisions},
		{"project_authorized_actions", &snap.Authorized},
		{"project_responsibility_records", &snap.Responsibility},
		{"project_responsibility_dispatches", &snap.Dispatches},
		{"runflows", &snap.Runflows},
	}
	for _, target := range targets {
		var exists int
		if err := f.e.store.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", target.table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", target.table, err)
		}
		if exists == 0 {
			continue
		}
		if err := f.e.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+target.table).Scan(target.dest); err != nil {
			t.Fatalf("count %s: %v", target.table, err)
		}
	}
	return snap
}

// lcPreflightReadOnly 在前后快照一致的前提下执行一次预检调用；快照变化
// 即视为预检产生了回合、认领、动作或委托写入，直接判红。
func lcPreflightReadOnly(t *testing.T, f *lcWakeRouteFixture, taskID string) (ProjectPilotPreflight, error) {
	t.Helper()
	before := lcPreflightState(t, f)
	got, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, taskID)
	after := lcPreflightState(t, f)
	if after != before {
		t.Fatalf("preflight(%s) wrote state: before=%+v after=%+v", taskID, before, after)
	}
	return got, err
}

func lcPreflightRegisterPilot(t *testing.T, f *lcWakeRouteFixture, taskID string, gen int64) {
	t.Helper()
	b := f.binds[taskID]
	if err := f.svc.SetProjectDialogActionPilot(&ProjectDialogActionPilot{
		ActorID: "operator-preflight", RootID: f.root, ProjectID: b.ProjectID,
		RootInstance: b.Ref.RootInstance, TaskID: taskID,
		BindingRevision: b.Ref.Revision, CutoverGeneration: gen,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("set dialog action pilot: %v", err)
	}
	t.Cleanup(func() { _ = f.svc.SetProjectDialogActionPilot(nil) })
}

func TestLCProjectPilotPreflight(t *testing.T) {
	t.Run("unbound_task_and_missing_task", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		unbound := "task-preflight-unbound"
		f.createTask(unbound)
		got, err := lcPreflightReadOnly(t, f, unbound)
		if err != nil {
			t.Fatalf("preflight unbound: %v", err)
		}
		if got.BindingState != ProjectPilotBindingNone || got.Reason == "" ||
			got.Owner != ProjectCutoverSideLegacy || got.OwnerRecorded ||
			got.Frozen || got.Generation != 0 || got.UnresolvedClaims != 0 ||
			got.MainSameGeneration || got.ExplicitPilot ||
			got.Pilot.Reason != "project task binding unavailable" || !got.ActionAuthorizationRequired {
			t.Fatalf("unbound preflight = %+v", got)
		}
		if _, err := lcPreflightReadOnly(t, f, "task-preflight-missing"); !errors.Is(err, ErrProjectCutoverTaskNotFound) {
			t.Fatalf("missing task err=%v, want task not found", err)
		}
	})

	t.Run("frozen_task_reports_frozen_legacy_owner", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		if st := f.freeze(task, 0); st.Generation != 1 {
			t.Fatalf("freeze state = %+v", st)
		}
		got, err := lcPreflightReadOnly(t, f, task)
		if err != nil {
			t.Fatalf("preflight frozen: %v", err)
		}
		if got.BindingState != ProjectPilotBindingBound || got.Reason != "" ||
			!got.OwnerRecorded || got.Owner != ProjectCutoverSideLegacy ||
			!got.Frozen || got.Phase != ProjectCutoverPhaseFrozen || got.Generation != 1 ||
			got.UnresolvedClaims != 0 || !got.MainSameGeneration || got.ExplicitPilot ||
			got.Pilot.Reason != "project task binding unavailable" || !got.ActionAuthorizationRequired {
			t.Fatalf("frozen preflight = %+v", got)
		}
	})

	t.Run("project_side_without_pilot_then_explicit_pilot", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		f.freeze(task, 0)
		if st := f.switchProject(task, 1); st.Owner != ProjectCutoverSideProject || st.Generation != 2 {
			t.Fatalf("switch state = %+v", st)
		}
		got, err := lcPreflightReadOnly(t, f, task)
		if err != nil {
			t.Fatalf("preflight project side: %v", err)
		}
		if got.BindingState != ProjectPilotBindingBound || got.Owner != ProjectCutoverSideProject ||
			got.Frozen || got.Generation != 2 || got.UnresolvedClaims != 0 ||
			!got.MainSameGeneration || got.ExplicitPilot ||
			got.Pilot.Reason != "project task binding unavailable" || !got.ActionAuthorizationRequired {
			t.Fatalf("project-side preflight = %+v", got)
		}
		lcPreflightRegisterPilot(t, f, task, 2)
		got, err = lcPreflightReadOnly(t, f, task)
		if err != nil {
			t.Fatalf("preflight with pilot: %v", err)
		}
		if !got.ExplicitPilot || !got.Pilot.Piloted || !got.Pilot.Eligible ||
			got.Pilot.TaskID != task || got.Pilot.CutoverGeneration != 2 ||
			got.Pilot.Reason != "" || got.Reason != "" || !got.ActionAuthorizationRequired {
			t.Fatalf("piloted preflight = %+v pilot=%+v", got, got.Pilot)
		}
	})

	t.Run("rollback_reports_legacy_owner_with_pilot_reason", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		f.freeze(task, 0)
		f.switchProject(task, 1)
		lcPreflightRegisterPilot(t, f, task, 2)
		if st := f.freeze(task, 2); st.Generation != 3 {
			t.Fatalf("second freeze state = %+v", st)
		}
		if st := f.rollbackLegacy(task, 3); st.Owner != ProjectCutoverSideLegacy || st.Generation != 4 {
			t.Fatalf("rollback state = %+v", st)
		}
		got, err := lcPreflightReadOnly(t, f, task)
		if err != nil {
			t.Fatalf("preflight rollback: %v", err)
		}
		if got.BindingState != ProjectPilotBindingBound || got.Owner != ProjectCutoverSideLegacy ||
			!got.OwnerRecorded || got.Frozen || got.Generation != 4 ||
			!got.MainSameGeneration || !got.ExplicitPilot || got.Pilot.Eligible ||
			!strings.Contains(got.Pilot.Reason, "owner=legacy") {
			t.Fatalf("rollback preflight = %+v pilot=%+v", got, got.Pilot)
		}
	})

	t.Run("lost_binding_distinct_from_unbound", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		f.freeze(task, 0)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`DELETE FROM project_contexts WHERE root_id=? AND task_id=?`, f.root, task); err != nil {
			t.Fatalf("drop task binding: %v", err)
		}
		got, err := lcPreflightReadOnly(t, f, task)
		if err != nil {
			t.Fatalf("preflight lost binding: %v", err)
		}
		if got.BindingState != ProjectPilotBindingLost || got.Reason == "" ||
			got.MainSameGeneration || got.ExplicitPilot {
			t.Fatalf("lost-binding preflight = %+v", got)
		}
	})
}

func TestLCProjectPilotPreflightOtherTask(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	f.freeze(lcCutoverTaskID, 0)
	f.switchProject(lcCutoverTaskID, 1)
	lcPreflightRegisterPilot(t, f, lcCutoverTaskID, 2)
	const other = "preflight-other"
	f.createTask(other)
	b := f.bindTask(other, 1)
	_, err := f.e.store.ProjectCutover().ClaimExecution(f.ctx, ProjectCutoverClaimRequest{
		RootID: f.root, TaskID: other, Binding: b, Side: ProjectCutoverSideLegacy, EffectID: "other-work",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := lcPreflightReadOnly(t, f, other)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExplicitPilot || got.Pilot.Eligible || got.Pilot.Piloted || got.Pilot.TaskID != "" || got.Pilot.Reason == "" || got.UnresolvedClaims != 1 {
		t.Fatalf("another task inherited pilot or lost its own claim: %+v", got)
	}
}
