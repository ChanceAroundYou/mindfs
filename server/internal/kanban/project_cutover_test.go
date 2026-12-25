package kanban

import (
	"testing"
)

// Project Router 8b 单节点调度归属切换原语（G-WTQ，
// docs/plans/2026-12-23-task-lifecycle.md 的 8b）。
//
// TestLCProjectCutover 用隔离临时库与屏障交错旧领取、冻结切换、换绑、重启、
// 回退，证明同一任务同一时刻只有一个调度归属、无双派、无错目标。
func TestLCProjectCutover(t *testing.T) {
	t.Run("缺记录默认旧方且只读对照不授权", lcCutoverTestDefaultAndClaim)
	t.Run("完整绑定矩阵与权威事实不符即拒绝", lcCutoverTestBindingMatrix)
	t.Run("冻结阻断新领取且核清后才切换回退", lcCutoverTestFreezeSwitchRollback)
	t.Run("换绑重锚与旧绑定失效", lcCutoverTestRebind)
	t.Run("重启保留冻结与未决不自动解封", lcCutoverTestRestart)
	t.Run("权威任务与Run在途阻挡切换", lcCutoverTestQuiescence)
	t.Run("屏障交错无双派无错目标", lcCutoverTestBarriers)
}

func lcCutoverTestDefaultAndClaim(t *testing.T) {
	e := lcCutoverNewEnv(t).setup(StatusPending)
	co := e.co()

	state, err := co.CurrentOwner(e.ctx, e.query(e.binding))
	if err != nil {
		t.Fatalf("CurrentOwner: %v", err)
	}
	if state.Owner != ProjectCutoverSideLegacy || state.Phase != ProjectCutoverPhaseActive ||
		state.Generation != 0 || state.Recorded || state.UnresolvedClaims != 0 {
		t.Fatalf("default state = %+v, want implicit active legacy gen 0", state)
	}
	if state.Binding != e.binding {
		t.Fatalf("default binding = %+v, want %+v", state.Binding, e.binding)
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover`); n != 0 {
		t.Fatalf("CurrentOwner created %d cutover rows, want read-only 0", n)
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover_claims`); n != 0 {
		t.Fatalf("CurrentOwner created %d claims, want read-only 0", n)
	}

	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideProject, "effect-readonly"))
	lcCutoverExpectErr(t, "project claim on implicit legacy", err, ErrProjectCutoverWrongOwner)
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideLegacy, "effect-readonly"))
	lcCutoverExpectErr(t, "wrong generation claim", err, ErrProjectCutoverGenerationConflict)
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover_claims`); n != 0 {
		t.Fatalf("rejected claims wrote %d rows, want 0", n)
	}

	first, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-1"))
	if err != nil {
		t.Fatalf("legacy claim: %v", err)
	}
	if first.State != ProjectCutoverClaimClaimed || first.Replayed || first.Generation != 0 ||
		first.BindingRevision != 1 || first.BindingHash == "" {
		t.Fatalf("first claim = %+v", first)
	}
	replay, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-1"))
	if err != nil || !replay.Replayed || replay.State != ProjectCutoverClaimClaimed || replay.EffectID != "effect-1" {
		t.Fatalf("replay = %+v err=%v, want replayed claimed", replay, err)
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover_claims`); n != 1 {
		t.Fatalf("claims after replay = %d, want 1", n)
	}

	state, err = co.CurrentOwner(e.ctx, e.query(e.binding))
	if err != nil || state.Generation != 0 || state.UnresolvedClaims != 1 || state.Recorded {
		t.Fatalf("state with unresolved claim = %+v err=%v", state, err)
	}

	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, "", ""))
	lcCutoverExpectErr(t, "resolve without evidence", err, ErrProjectCutoverEvidenceMissing)
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, "{not-json", ""))
	lcCutoverExpectErr(t, "resolve with invalid evidence", err, ErrProjectCutoverInvalidRequest)
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, `{"receipt":"r"}`, "run-missing"))
	lcCutoverExpectErr(t, "resolve with foreign run", err, ErrProjectCutoverEvidenceMissing)
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "missing-effect", ProjectCutoverOutcomeResolved, `{"receipt":"r"}`, ""))
	lcCutoverExpectErr(t, "settle unknown effect", err, ErrProjectCutoverClaimNotFound)

	lcCutoverAddRun(t, e.store, lcCutoverTaskID, "run-cut-1", RunflowNodeSuccess)
	settled, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, `{"receipt":"r-1"}`, "run-cut-1"))
	if err != nil || settled.State != ProjectCutoverClaimResolved || settled.RunID != "run-cut-1" {
		t.Fatalf("settle resolved = %+v err=%v", settled, err)
	}
	again, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, `{"receipt":"r-1"}`, "run-cut-1"))
	if err != nil || again.State != ProjectCutoverClaimResolved || again.EvidenceJSON != `{"receipt":"r-1"}` {
		t.Fatalf("idempotent settle = %+v err=%v", again, err)
	}
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeResolved, `{"receipt":"different"}`, "run-cut-1"))
	lcCutoverExpectErr(t, "re-settle with different evidence", err, ErrProjectCutoverClaimConflict)
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-1", ProjectCutoverOutcomeUnknown, "", ""))
	lcCutoverExpectErr(t, "downgrade resolved to unknown", err, ErrProjectCutoverClaimConflict)
	_, err = co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideProject, "effect-1", ProjectCutoverOutcomeResolved, `{"receipt":"r-1"}`, ""))
	lcCutoverExpectErr(t, "settle wrong side", err, ErrProjectCutoverClaimConflict)

	if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-2")); err != nil {
		t.Fatalf("claim effect-2: %v", err)
	}
	unknown, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-2", ProjectCutoverOutcomeUnknown, "", ""))
	if err != nil || unknown.State != ProjectCutoverClaimUnknown {
		t.Fatalf("mark unknown = %+v err=%v", unknown, err)
	}
	state, err = co.CurrentOwner(e.ctx, e.query(e.binding))
	if err != nil || state.UnresolvedClaims != 1 {
		t.Fatalf("unknown must stay unresolved: %+v err=%v", state, err)
	}
	if resolved, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-2", ProjectCutoverOutcomeResolved, `{"receipt":"late"}`, "")); err != nil ||
		resolved.State != ProjectCutoverClaimResolved {
		t.Fatalf("late resolve unknown = %+v err=%v", resolved, err)
	}
}

func lcCutoverTestBindingMatrix(t *testing.T) {
	e := lcCutoverNewEnv(t).setup(StatusPending)
	base := e.binding
	variants := []struct {
		name   string
		bind   ProjectContext
		rootID string
		taskID string
		want   error
	}{
		{"空绑定", ProjectContext{}, e.root.ID, lcCutoverTaskID, ErrProjectCutoverInvalidRequest},
		{"会话key非派生", func() ProjectContext {
			b := base
			b.SessionKey = "router-p-forged"
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverInvalidRequest},
		{"Ref与字段不一致", func() ProjectContext {
			b := base
			b.Ref.Revision = 9
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverInvalidRequest},
		{"根不符", func() ProjectContext {
			b := lcCutoverBindingVariant("root-other", lcCutoverTaskID, base.ContextKey, base.OwnerID, base.NodeID, base.RootInstance, 1)
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"任务不符", func() ProjectContext {
			b := base
			b.TaskID = "task-other"
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"上下文不符", func() ProjectContext {
			b := base
			b.ContextKey = "task-other"
			b.SessionKey = RouterSessionKeyForProjectContext(b.ProjectID, b.ContextKey)
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"负责人不符", func() ProjectContext {
			b := base
			b.OwnerID = "owner-other"
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"节点不符", func() ProjectContext {
			b := base
			b.NodeID = "node-other"
			b.Ref.NodeID = "node-other"
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"根实例不符", func() ProjectContext {
			b := base
			b.RootInstance = "instance-other"
			b.Ref.RootInstance = "instance-other"
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
		{"版本不符", func() ProjectContext {
			b := base
			b.Revision = 2
			b.Ref.Revision = 2
			return b
		}(), e.root.ID, lcCutoverTaskID, ErrProjectCutoverTargetMismatch},
	}
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.co().CurrentOwner(e.ctx, ProjectCutoverQuery{RootID: tc.rootID, TaskID: tc.taskID, Binding: tc.bind})
			lcCutoverExpectErr(t, "CurrentOwner", err, tc.want)
			_, err = e.co().ClaimExecution(e.ctx, ProjectCutoverClaimRequest{
				RootID: tc.rootID, TaskID: tc.taskID, Binding: tc.bind, ExpectedGeneration: 0,
				Side: ProjectCutoverSideLegacy, EffectID: "effect-bad",
			})
			lcCutoverExpectErr(t, "ClaimExecution", err, tc.want)
			_, err = e.co().Freeze(e.ctx, ProjectCutoverRequest{RootID: tc.rootID, TaskID: tc.taskID, Binding: tc.bind})
			lcCutoverExpectErr(t, "Freeze", err, tc.want)
		})
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover`); n != 0 {
		t.Fatalf("invalid requests wrote %d cutover rows", n)
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover_claims`); n != 0 {
		t.Fatalf("invalid requests wrote %d claims", n)
	}

	authoritative := []struct {
		name   string
		mutate func(t *testing.T, e *lcCutoverEnv)
		want   error
	}{
		{"上下文行缺失", func(t *testing.T, e *lcCutoverEnv) {
			if _, err := e.store.db.ExecContext(e.ctx, `DELETE FROM project_contexts`); err != nil {
				t.Fatal(err)
			}
		}, ErrProjectCutoverTargetMismatch},
		{"负责人权威不同", func(t *testing.T, e *lcCutoverEnv) {
			if _, err := e.store.db.ExecContext(e.ctx, `UPDATE project_owners SET owner_id = 'owner-other'`); err != nil {
				t.Fatal(err)
			}
		}, ErrProjectCutoverTargetMismatch},
		{"任务根不符", func(t *testing.T, e *lcCutoverEnv) {
			if _, err := e.store.db.ExecContext(e.ctx, `UPDATE tasks SET root_id = 'root-other'`); err != nil {
				t.Fatal(err)
			}
		}, ErrProjectCutoverTargetMismatch},
		{"两个上下文绑定同一任务", func(t *testing.T, e *lcCutoverEnv) {
			_, err := e.store.db.ExecContext(e.ctx, `
INSERT INTO project_contexts(
  project_id, context_key, owner_id, node_id, root_id, root_instance, revision,
  task_id, session_key, created_at, updated_at
) VALUES (?, 'task-also-cut', ?, ?, ?, ?, 1, ?, ?, '2026-12-25T00:00:00Z', '2026-12-25T00:00:00Z')`,
				lcCutoverProjectID, lcCutoverOwnerID, lcCutoverNodeID, e.root.ID,
				lcCutoverInstanceID, lcCutoverTaskID, "derived")
			if err != nil {
				t.Fatal(err)
			}
		}, ErrProjectCutoverTargetMismatch},
	}
	for _, tc := range authoritative {
		t.Run("权威:"+tc.name, func(t *testing.T) {
			e := lcCutoverNewEnv(t).setup(StatusPending)
			tc.mutate(t, e)
			_, err := e.co().CurrentOwner(e.ctx, e.query(e.binding))
			lcCutoverExpectErr(t, "CurrentOwner", err, tc.want)
			_, err = e.co().Freeze(e.ctx, e.req(e.binding, 0))
			lcCutoverExpectErr(t, "Freeze", err, tc.want)
		})
	}
	t.Run("权威:任务不存在", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		missing := lcCutoverDefaultBinding(e.root.ID, "task-missing", 1)
		_, err := e.co().CurrentOwner(e.ctx, ProjectCutoverQuery{
			RootID: e.root.ID, TaskID: "task-missing", Binding: missing,
		})
		lcCutoverExpectErr(t, "CurrentOwner missing task", err, ErrProjectCutoverTaskNotFound)
	})
}

func lcCutoverTestFreezeSwitchRollback(t *testing.T) {
	e := lcCutoverNewEnv(t).setup(StatusPending)
	co := e.co()

	_, err := co.SwitchToProject(e.ctx, e.req(e.binding, 0))
	lcCutoverExpectErr(t, "switch without freeze", err, ErrProjectCutoverNotFrozen)
	_, err = co.RollbackToLegacy(e.ctx, e.req(e.binding, 0))
	lcCutoverExpectErr(t, "rollback without freeze", err, ErrProjectCutoverNotFrozen)
	_, err = co.Freeze(e.ctx, e.req(e.binding, 7))
	lcCutoverExpectErr(t, "freeze wrong implicit generation", err, ErrProjectCutoverGenerationConflict)

	if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-frozen")); err != nil {
		t.Fatalf("claim before freeze: %v", err)
	}
	frozen, err := co.Freeze(e.ctx, e.req(e.binding, 0))
	if err != nil || frozen.Phase != ProjectCutoverPhaseFrozen || frozen.Generation != 1 ||
		frozen.Owner != ProjectCutoverSideLegacy || frozen.UnresolvedClaims != 1 || !frozen.Recorded {
		t.Fatalf("freeze = %+v err=%v", frozen, err)
	}
	again, err := co.Freeze(e.ctx, e.req(e.binding, 1))
	if err != nil || again.Generation != 1 || again.Phase != ProjectCutoverPhaseFrozen {
		t.Fatalf("idempotent freeze = %+v err=%v", again, err)
	}
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideLegacy, "effect-frozen-2"))
	lcCutoverExpectErr(t, "new legacy claim while frozen", err, ErrProjectCutoverFrozen)
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideProject, "effect-frozen-3"))
	lcCutoverExpectErr(t, "new project claim while frozen", err, ErrProjectCutoverFrozen)
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-frozen"))
	lcCutoverExpectErr(t, "replay while frozen", err, ErrProjectCutoverFrozen)
	_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
	lcCutoverExpectErr(t, "switch with claimed effect", err, ErrProjectCutoverPendingEffects)

	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-frozen", ProjectCutoverOutcomeUnknown, "", "")); err != nil {
		t.Fatalf("mark unknown: %v", err)
	}
	_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
	lcCutoverExpectErr(t, "switch with unknown effect", err, ErrProjectCutoverPendingEffects)
	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-frozen", ProjectCutoverOutcomeResolved, `{"receipt":"legacy-1"}`, "")); err != nil {
		t.Fatalf("resolve effect: %v", err)
	}
	switched, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1))
	if err != nil || switched.Owner != ProjectCutoverSideProject || switched.Phase != ProjectCutoverPhaseActive ||
		switched.Generation != 2 || switched.UnresolvedClaims != 0 {
		t.Fatalf("switch = %+v err=%v", switched, err)
	}

	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideLegacy, "effect-after-switch"))
	lcCutoverExpectErr(t, "legacy claim after switch", err, ErrProjectCutoverWrongOwner)
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideProject, "effect-frozen"))
	lcCutoverExpectErr(t, "reuse resolved legacy effect on project side", err, ErrProjectCutoverClaimConflict)
	projectClaim, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideProject, "effect-project"))
	if err != nil || projectClaim.Side != ProjectCutoverSideProject || projectClaim.Generation != 2 {
		t.Fatalf("project claim = %+v err=%v", projectClaim, err)
	}
	_, err = co.RollbackToLegacy(e.ctx, e.req(e.binding, 2))
	lcCutoverExpectErr(t, "rollback without freeze", err, ErrProjectCutoverNotFrozen)
	frozen2, err := co.Freeze(e.ctx, e.req(e.binding, 2))
	if err != nil || frozen2.Phase != ProjectCutoverPhaseFrozen || frozen2.Generation != 3 ||
		frozen2.Owner != ProjectCutoverSideProject || frozen2.UnresolvedClaims != 1 {
		t.Fatalf("wrap-up freeze = %+v err=%v", frozen2, err)
	}
	_, err = co.RollbackToLegacy(e.ctx, e.req(e.binding, 3))
	lcCutoverExpectErr(t, "rollback with claimed project effect", err, ErrProjectCutoverPendingEffects)
	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideProject, "effect-project", ProjectCutoverOutcomeResolved, `{"receipt":"p-1"}`, "")); err != nil {
		t.Fatalf("settle project effect: %v", err)
	}
	rolled, err := co.RollbackToLegacy(e.ctx, e.req(e.binding, 3))
	if err != nil || rolled.Owner != ProjectCutoverSideLegacy || rolled.Phase != ProjectCutoverPhaseActive ||
		rolled.Generation != 4 || !rolled.Recorded {
		t.Fatalf("rollback = %+v err=%v", rolled, err)
	}
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 4, ProjectCutoverSideProject, "effect-after-rollback"))
	lcCutoverExpectErr(t, "project claim after rollback", err, ErrProjectCutoverWrongOwner)
	if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 4, ProjectCutoverSideLegacy, "effect-legacy-again")); err != nil {
		t.Fatalf("legacy claim after rollback: %v", err)
	}
	if n := lcCutoverRowCount(t, e.store, `SELECT COUNT(*) FROM project_task_cutover`); n != 1 {
		t.Fatalf("cutover rows = %d, want single preserved row", n)
	}
}

func lcCutoverTestRebind(t *testing.T) {
	e := lcCutoverNewEnv(t).setup(StatusPending)
	co := e.co()
	if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-old")); err != nil {
		t.Fatal(err)
	}
	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-old", ProjectCutoverOutcomeResolved, `{"receipt":"old"}`, "")); err != nil {
		t.Fatal(err)
	}
	if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
		t.Fatal(err)
	}

	next := lcCutoverBindingVariant(e.root.ID, lcCutoverTaskID, "task-cut-moved", lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 2)
	lcCutoverRebind(t, e.store, e.binding, next)

	_, err := co.CurrentOwner(e.ctx, e.query(e.binding))
	lcCutoverExpectErr(t, "old binding read-only", err, ErrProjectCutoverTargetMismatch)
	_, err = co.Freeze(e.ctx, e.req(e.binding, 1))
	lcCutoverExpectErr(t, "old binding freeze", err, ErrProjectCutoverTargetMismatch)
	_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideLegacy, "effect-old-stale"))
	lcCutoverExpectErr(t, "old binding claim", err, ErrProjectCutoverTargetMismatch)
	_, err = co.CurrentOwner(e.ctx, e.query(next))
	lcCutoverExpectErr(t, "new binding against old recorded freeze", err, ErrProjectCutoverBindingMismatch)
	_, err = co.SwitchToProject(e.ctx, e.req(next, 1))
	lcCutoverExpectErr(t, "switch without re-anchor freeze", err, ErrProjectCutoverBindingMismatch)

	reanchored, err := co.Freeze(e.ctx, e.req(next, 1))
	if err != nil || reanchored.Phase != ProjectCutoverPhaseFrozen || reanchored.Generation != 2 ||
		reanchored.Owner != ProjectCutoverSideLegacy || reanchored.Binding != next {
		t.Fatalf("re-anchor freeze = %+v err=%v", reanchored, err)
	}
	_, err = co.ClaimExecution(e.ctx, e.claimReq(next, 2, ProjectCutoverSideLegacy, "effect-old-again"))
	lcCutoverExpectErr(t, "claim while re-anchored frozen", err, ErrProjectCutoverFrozen)
	switched, err := co.SwitchToProject(e.ctx, e.req(next, 2))
	if err != nil || switched.Owner != ProjectCutoverSideProject || switched.Generation != 3 || switched.Binding != next {
		t.Fatalf("switch on new binding = %+v err=%v", switched, err)
	}
	if _, err := co.ClaimExecution(e.ctx, e.claimReq(next, 3, ProjectCutoverSideProject, "effect-new")); err != nil {
		t.Fatalf("project claim on new binding: %v", err)
	}

	bumped := lcCutoverBindingVariant(e.root.ID, lcCutoverTaskID, "task-cut-moved", lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 3)
	lcCutoverRebind(t, e.store, next, bumped)
	_, err = co.CurrentOwner(e.ctx, e.query(next))
	lcCutoverExpectErr(t, "revision bump invalidates old binding", err, ErrProjectCutoverTargetMismatch)
	_, err = co.CurrentOwner(e.ctx, e.query(bumped))
	lcCutoverExpectErr(t, "revision bump needs re-anchor", err, ErrProjectCutoverBindingMismatch)
	reanchored, err = co.Freeze(e.ctx, e.req(bumped, 3))
	if err != nil || reanchored.Generation != 4 || reanchored.Owner != ProjectCutoverSideProject {
		t.Fatalf("freeze after revision bump = %+v err=%v", reanchored, err)
	}
	_, err = co.SwitchToProject(e.ctx, e.req(bumped, 4))
	lcCutoverExpectErr(t, "unresolved project effect survives rebind", err, ErrProjectCutoverPendingEffects)
}

func lcCutoverTestRestart(t *testing.T) {
	e := lcCutoverNewEnv(t).setup(StatusPending)
	co := e.co()
	if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-restart")); err != nil {
		t.Fatal(err)
	}
	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-restart", ProjectCutoverOutcomeUnknown, `{"lost":true}`, "")); err != nil {
		t.Fatal(err)
	}
	if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
		t.Fatal(err)
	}

	for round := 1; round <= 2; round++ {
		co = e.reopen()
		state, err := co.CurrentOwner(e.ctx, e.query(e.binding))
		if err != nil || state.Phase != ProjectCutoverPhaseFrozen || state.Generation != 1 ||
			state.UnresolvedClaims != 1 || !state.Recorded {
			t.Fatalf("after restart %d state = %+v err=%v", round, state, err)
		}
		frozenAgain, err := co.Freeze(e.ctx, e.req(e.binding, 1))
		if err != nil || frozenAgain.Phase != ProjectCutoverPhaseFrozen || frozenAgain.Generation != 1 {
			t.Fatalf("freeze after restart %d = %+v err=%v", round, frozenAgain, err)
		}
		_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideLegacy, "effect-after-restart"))
		lcCutoverExpectErr(t, "legacy claim after restart", err, ErrProjectCutoverFrozen)
		_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 1, ProjectCutoverSideProject, "effect-after-restart"))
		lcCutoverExpectErr(t, "project claim after restart", err, ErrProjectCutoverFrozen)
		_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		lcCutoverExpectErr(t, "switch with persisted unknown", err, ErrProjectCutoverPendingEffects)
	}

	if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-restart", ProjectCutoverOutcomeResolved, `{"receipt":"recovered"}`, "")); err != nil {
		t.Fatalf("resolve persisted unknown: %v", err)
	}
	co = e.reopen()
	switched, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1))
	if err != nil || switched.Owner != ProjectCutoverSideProject || switched.Generation != 2 {
		t.Fatalf("switch after restart+resolve = %+v err=%v", switched, err)
	}
}
