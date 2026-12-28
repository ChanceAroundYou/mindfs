package kanban

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Project Router 第十四批（G-WTQ）：Service 层单任务受控操作的隔离验收。
// 复用 lcNewWakeRouteFixture 的切流现场，按真实状态机演练：冻结 → 已冻结且
// 无未决时切项目方 → 登记有到期时间的唯一试点 → 撤销 → 冻结后回退旧方。
// 每次操作都按 root、task、期望代次与权威同代主上下文校验；旧请求、错任务、
// 未决阻塞必须原样报错不被吞掉，试点冲突不得自动抢占，重启后凭持久记录
// 继续受控操作并可安全重试。受控操作不自行授权、不调模型、不启动 Run、
// 不改任何线上状态。

// lcControlToProject 用受控操作把任务推到项目方活跃，返回当前代次。
func lcControlToProject(t *testing.T, f *lcWakeRouteFixture, taskID string) int64 {
	t.Helper()
	pre, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, taskID, 0)
	if err != nil {
		t.Fatalf("control freeze %s: %v", taskID, err)
	}
	if pre.Generation != 1 || !pre.Frozen {
		t.Fatalf("freeze preflight = %+v", pre)
	}
	pre, err = f.svc.ProjectPilotSwitchToProjectTask(f.ctx, f.root, taskID, pre.Generation)
	if err != nil {
		t.Fatalf("control switch %s: %v", taskID, err)
	}
	if pre.Owner != ProjectCutoverSideProject || pre.Phase != ProjectCutoverPhaseActive ||
		pre.Generation != 2 || !pre.MainSameGeneration {
		t.Fatalf("switch preflight = %+v", pre)
	}
	return pre.Generation
}

func TestLCProjectPilotControl(t *testing.T) {
	t.Run("controlled_sequence_freeze_switch_register_revoke_rollback", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		gen := lcControlToProject(t, f, task)

		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 1, "operator-control", time.Hour); !errors.Is(err, ErrProjectCutoverGenerationConflict) {
			t.Fatalf("stale register: %v", err)
		}
		pre, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour)
		if err != nil {
			t.Fatalf("register pilot: %v", err)
		}
		if !pre.ExplicitPilot || !pre.Pilot.Piloted || !pre.Pilot.Eligible ||
			pre.Pilot.TaskID != task || pre.Pilot.CutoverGeneration != gen || pre.Pilot.Reason != "" {
			t.Fatalf("registered preflight = %+v pilot=%+v", pre, pre.Pilot)
		}
		if !pre.ActionAuthorizationRequired {
			t.Fatalf("register must not waive action authorization: %+v", pre)
		}

		if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 1); !errors.Is(err, ErrProjectCutoverGenerationConflict) {
			t.Fatalf("stale revoke: %v", err)
		}
		pre, err = f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 2)
		if err != nil {
			t.Fatalf("revoke pilot: %v", err)
		}
		if pre.ExplicitPilot || pre.Pilot.Reason != "project task binding unavailable" {
			t.Fatalf("revoked preflight = %+v pilot=%+v", pre, pre.Pilot)
		}

		pre, err = f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, gen)
		if err != nil {
			t.Fatalf("freeze before rollback: %v", err)
		}
		if pre.Generation != gen+1 || !pre.Frozen {
			t.Fatalf("freeze preflight = %+v", pre)
		}
		pre, err = f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, task, pre.Generation)
		if err != nil {
			t.Fatalf("rollback: %v", err)
		}
		if pre.Owner != ProjectCutoverSideLegacy || pre.Generation != gen+2 ||
			pre.Phase != ProjectCutoverPhaseActive || !pre.OwnerRecorded {
			t.Fatalf("rollback preflight = %+v", pre)
		}
	})

	t.Run("stale_requests_and_wrong_generation_are_not_swallowed", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		// 未冻结先回退：不吞掉「必须先冻结」的阻塞原因。
		_, err := f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, task, 0)
		if !errors.Is(err, ErrProjectCutoverNotFrozen) {
			t.Fatalf("unfrozen rollback err=%v, want not frozen", err)
		}
		if _, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 0); err != nil {
			t.Fatalf("freeze: %v", err)
		}
		_, err = f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 0)
		if !errors.Is(err, ErrProjectCutoverGenerationConflict) {
			t.Fatalf("stale freeze err=%v, want generation conflict", err)
		}
		_, err = f.svc.ProjectPilotSwitchToProjectTask(f.ctx, f.root, task, 0)
		if !errors.Is(err, ErrProjectCutoverGenerationConflict) {
			t.Fatalf("stale switch err=%v, want generation conflict", err)
		}
		// 安全重试：带正确代次即可推进。
		pre, err := f.svc.ProjectPilotSwitchToProjectTask(f.ctx, f.root, task, 1)
		if err != nil {
			t.Fatalf("retry switch: %v", err)
		}
		if pre.Owner != ProjectCutoverSideProject || pre.Generation != 2 {
			t.Fatalf("retry switch preflight = %+v", pre)
		}
	})

	t.Run("wrong_task_targets_are_rejected_with_reason", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		unbound := "task-control-unbound"
		f.createTask(unbound)
		_, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, unbound, 0)
		if !errors.Is(err, ErrProjectCutoverTargetMismatch) {
			t.Fatalf("unbound freeze err=%v, want target mismatch", err)
		}
		_, err = f.svc.ProjectPilotFreezeTask(f.ctx, f.root, "task-control-missing", 0)
		if !errors.Is(err, ErrProjectCutoverTaskNotFound) {
			t.Fatalf("missing task err=%v, want task not found", err)
		}
		other := "task-control-legacy"
		f.createTask(other)
		f.bindTask(other, 1)
		_, err = f.svc.ProjectPilotRegister(f.ctx, f.root, other, 0, "operator-control", time.Hour)
		if !errors.Is(err, ErrProjectCutoverWrongOwner) {
			t.Fatalf("legacy-side register err=%v, want wrong owner", err)
		}
		// 失败不留残余：登记失败后不得暴露任何试点。
		pre, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, other)
		if err != nil {
			t.Fatalf("preflight after failed register: %v", err)
		}
		if pre.ExplicitPilot || pre.Pilot.Piloted {
			t.Fatalf("failed register exposed pilot: %+v", pre)
		}
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, 0, " ", time.Hour); !errors.Is(err, ErrProjectDialogActionPilotInvalid) {
			t.Fatalf("blank actor err=%v, want invalid pilot", err)
		}
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, 0, "operator-control", 0); !errors.Is(err, ErrProjectDialogActionPilotInvalid) {
			t.Fatalf("zero ttl err=%v, want invalid pilot (expiry required)", err)
		}
	})

	t.Run("unresolved_claims_block_switch_and_rollback_then_settle_retries", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		if _, err := f.e.co().ClaimExecution(f.ctx, ProjectCutoverClaimRequest{
			RootID: f.root, TaskID: task, Binding: f.binds[task],
			ExpectedGeneration: 0, Side: ProjectCutoverSideLegacy, EffectID: "pending-effect",
		}); err != nil {
			t.Fatalf("claim: %v", err)
		}
		if _, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 0); err != nil {
			t.Fatalf("freeze with pending claim: %v", err)
		}
		_, err := f.svc.ProjectPilotSwitchToProjectTask(f.ctx, f.root, task, 1)
		if !errors.Is(err, ErrProjectCutoverPendingEffects) {
			t.Fatalf("switch with pending claim err=%v, want pending effects", err)
		}
		_, err = f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, task, 1)
		if !errors.Is(err, ErrProjectCutoverPendingEffects) {
			t.Fatalf("rollback with pending claim err=%v, want pending effects", err)
		}
		// 结清后安全重试：失败原因可查，重试走同一入口。
		if _, err := f.e.co().SettleExecution(f.ctx, ProjectCutoverSettleRequest{
			RootID: f.root, TaskID: task, EffectID: "pending-effect",
			Side: ProjectCutoverSideLegacy, Outcome: ProjectCutoverOutcomeResolved,
			EvidenceJSON: `{"note":"settled"}`,
		}); err != nil {
			t.Fatalf("settle: %v", err)
		}
		pre, err := f.svc.ProjectPilotSwitchToProjectTask(f.ctx, f.root, task, 1)
		if err != nil {
			t.Fatalf("switch after settle: %v", err)
		}
		if pre.Owner != ProjectCutoverSideProject || pre.Generation != 2 || pre.UnresolvedClaims != 0 {
			t.Fatalf("post-settle preflight = %+v", pre)
		}
	})

	t.Run("registered_pilot_is_unique_and_never_preempted", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		lcControlToProject(t, f, task)
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); err != nil {
			t.Fatalf("register: %v", err)
		}
		other := "task-control-other"
		f.createTask(other)
		f.bindTask(other, 1)
		f.freeze(other, 0)
		f.switchProject(other, 1)
		// 另一任务的合格试点不得抢占已登记试点；同任务重复登记也必须显式撤销。
		_, err := f.svc.ProjectPilotRegister(f.ctx, f.root, other, 2, "operator-two", time.Hour)
		if !errors.Is(err, ErrProjectPilotControlPilotConflict) {
			t.Fatalf("cross-task register err=%v, want pilot conflict", err)
		}
		_, err = f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", 2*time.Hour)
		if !errors.Is(err, ErrProjectPilotControlPilotConflict) {
			t.Fatalf("same-task re-register err=%v, want pilot conflict", err)
		}
		_, err = f.svc.ProjectPilotRevoke(f.ctx, f.root, other, 2)
		if !errors.Is(err, ErrProjectPilotControlPilotConflict) {
			t.Fatalf("revoke other task err=%v, want pilot conflict", err)
		}
		// 原试点未被抢占或误撤：仍可查明并安全撤销。
		pre, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, task)
		if err != nil {
			t.Fatalf("preflight after conflicts: %v", err)
		}
		if !pre.ExplicitPilot || !pre.Pilot.Eligible {
			t.Fatalf("original pilot disturbed: %+v pilot=%+v", pre, pre.Pilot)
		}
		if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, lcCutoverTaskID+"-nope", 2); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
			t.Fatalf("revoke wrong id err=%v, want pilot conflict", err)
		}
		if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 2); err != nil {
			t.Fatalf("revoke registered: %v", err)
		}
		if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 2); !errors.Is(err, ErrProjectPilotControlNoPilot) {
			t.Fatalf("double revoke err=%v, want no pilot", err)
		}
	})

	t.Run("restart_keeps_records_and_control_ops_stay_retryable", func(t *testing.T) {
		f := lcNewWakeRouteFixture(t)
		task := lcCutoverTaskID
		lcControlToProject(t, f, task)
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); err != nil {
			t.Fatalf("register before restart: %v", err)
		}
		f.restart()
		// 重启后旧代次请求仍被拒，正确代次可继续推进。
		_, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 1)
		if !errors.Is(err, ErrProjectCutoverGenerationConflict) {
			t.Fatalf("post-restart stale freeze err=%v, want generation conflict", err)
		}
		pre, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, task, 2)
		if err != nil {
			t.Fatalf("post-restart freeze: %v", err)
		}
		if pre.Generation != 3 || !pre.Frozen {
			t.Fatalf("post-restart freeze preflight = %+v", pre)
		}
		pre, err = f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, task, pre.Generation)
		if err != nil {
			t.Fatalf("post-restart rollback: %v", err)
		}
		if pre.Owner != ProjectCutoverSideLegacy || pre.Generation != 4 {
			t.Fatalf("post-restart rollback preflight = %+v", pre)
		}
		// 试点登记是进程内事实：回退后仍可查、不再合格，可显式撤销。
		pre, err = f.svc.ProjectPilotPreflight(f.ctx, f.root, task)
		if err != nil {
			t.Fatalf("preflight after restart: %v", err)
		}
		if !pre.ExplicitPilot || pre.Pilot.Eligible ||
			!strings.Contains(pre.Pilot.Reason, "owner=legacy") {
			t.Fatalf("post-restart pilot preflight = %+v pilot=%+v", pre, pre.Pilot)
		}
		if _, err := f.svc.ProjectPilotRevoke(f.ctx, f.root, task, 4); err != nil {
			t.Fatalf("post-restart revoke: %v", err)
		}
	})
}

func TestProjectPilotExpiredRenewalAfterRestart(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	lcControlToProject(t, f, task)
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour); err != nil {
		t.Fatal(err)
	}
	store, err := f.svc.taskStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(f.ctx, `UPDATE project_pilot_registration SET expires_ns=? WHERE root_id=?`, time.Now().Add(-time.Minute).UnixNano(), f.root); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.svc.SetApprovalUserProvider(func() string { return "operator-control" })
	pre, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, task)
	if err != nil || !pre.PilotExpired || !pre.PilotRenewable || pre.Pilot.Eligible || !strings.Contains(pre.Pilot.Reason, "expired") {
		t.Fatalf("expired preflight: %+v %v", pre, err)
	}
	if _, err = f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "other", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("other actor: %v", err)
	}
	pre, err = f.svc.ProjectPilotRegister(f.ctx, f.root, task, 2, "operator-control", time.Hour)
	if err != nil || pre.PilotExpired || !pre.Pilot.Eligible {
		t.Fatalf("renew: %+v %v", pre, err)
	}
}

func TestTaskProjectManagementProjection(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	check := func(want bool) {
		t.Helper()
		d, err := f.e.store.GetDetail(f.ctx, lcCutoverTaskID)
		if err != nil || d.Task.ProjectManaged != want {
			t.Fatalf("detail managed=%v want=%v err=%v", d.Task.ProjectManaged, want, err)
		}
		rows, err := f.e.store.ListTasks(f.ctx, ListTasksOptions{TaskID: lcCutoverTaskID})
		if err != nil || len(rows) != 1 || rows[0].ProjectManaged != want {
			t.Fatalf("list want managed=%v err=%v", want, err)
		}
	}
	check(false)
	generation := lcControlToProject(t, f, lcCutoverTaskID)
	check(true)
	frozen, err := f.svc.ProjectPilotFreezeTask(f.ctx, f.root, lcCutoverTaskID, generation)
	if err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err = f.svc.ProjectPilotRollbackToLegacyTask(f.ctx, f.root, lcCutoverTaskID, frozen.Generation); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestProjectOwnerRegistrationHasStableRevision(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	gen := lcControlToProject(t, f, lcCutoverTaskID)
	bind := func() int64 {
		t.Helper()
		pre, err := f.svc.BindProjectTask(f.ctx, f.root, lcCutoverTaskID, gen, "operator")
		if err != nil || !pre.Pilot.Eligible || !pre.PilotExpiresAt.IsZero() || pre.PilotRevision == 0 {
			t.Fatalf("bind: %+v %v", pre, err)
		}
		return pre.PilotRevision
	}
	old := bind()
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("replacement: %v", err)
	}
	fresh := NewService(testRoots{root: f.e.root})
	fresh.stores = map[string]*TaskStore{f.root: f.e.store}
	pre, err := fresh.ProjectPilotPreflight(f.ctx, f.root, lcCutoverTaskID)
	if err != nil || !pre.Pilot.Eligible || pre.PilotRevision != old || !pre.PilotExpiresAt.IsZero() {
		t.Fatalf("restart: %+v %v", pre, err)
	}
	if _, err = fresh.ProjectPilotRevoke(f.ctx, f.root, lcCutoverTaskID, gen); err != nil {
		t.Fatal(err)
	}
	if f.svc.taskPilot(f.root, lcCutoverTaskID) != nil {
		t.Fatal("revoked task still managed")
	}
	if bind() == old {
		t.Fatal("old approval identity survived rebind")
	}
}
