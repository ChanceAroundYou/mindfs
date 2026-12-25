package kanban

import (
	"errors"
	"sync"
	"testing"
)

// Project Router 8b（G-WTQ）：屏障交错旧领取、冻结、切换、回退与换绑。
// 断言的不变量：同一 effect 最多派发一次；同一时刻只有一个有效归属方；
// 旧绑定不能把效果派给新目标；失败请求不留下账本行。

type lcCutoverGate struct {
	ready   sync.WaitGroup
	done    sync.WaitGroup
	release chan struct{}
}

func newLcCutoverGate(n int) *lcCutoverGate {
	g := &lcCutoverGate{release: make(chan struct{})}
	g.ready.Add(n)
	g.done.Add(n)
	return g
}

func (g *lcCutoverGate) run(fn func()) {
	go func() {
		g.ready.Done()
		<-g.release
		defer g.done.Done()
		fn()
	}()
}

func (g *lcCutoverGate) hold() {
	g.ready.Wait()
	close(g.release)
	g.done.Wait()
}

type lcCutoverClaimOutcome struct {
	claim ProjectCutoverClaim
	err   error
}

type lcCutoverTransitionOutcome struct {
	state ProjectCutoverState
	err   error
}

func lcCutoverTestBarriers(t *testing.T) {
	t.Run("旧领取与冻结交错后切换不给旧方或同效果双派", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		co := e.co()
		gate := newLcCutoverGate(2)
		var claimOut lcCutoverClaimOutcome
		var freezeOut lcCutoverTransitionOutcome
		gate.run(func() {
			claimOut.claim, claimOut.err = co.ClaimExecution(e.ctx,
				e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-race"))
		})
		gate.run(func() {
			freezeOut.state, freezeOut.err = co.Freeze(e.ctx, e.req(e.binding, 0))
		})
		gate.hold()
		if freezeOut.err != nil {
			t.Fatalf("freeze in barrier failed: %v", freezeOut.err)
		}
		if freezeOut.state.Phase != ProjectCutoverPhaseFrozen || freezeOut.state.Generation != 1 {
			t.Fatalf("freeze state = %+v", freezeOut.state)
		}
		dispatched := map[string]int{}
		if claimOut.err == nil {
			dispatched[claimOut.claim.EffectID]++
			state, err := co.CurrentOwner(e.ctx, e.query(e.binding))
			if err != nil || state.UnresolvedClaims != 1 || state.Generation != 1 {
				t.Fatalf("claim-won state = %+v err=%v", state, err)
			}
			_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
			lcCutoverExpectErr(t, "switch before settling raced claim", err, ErrProjectCutoverPendingEffects)
			if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-race",
				ProjectCutoverOutcomeResolved, `{"receipt":"race"}`, "")); err != nil {
				t.Fatalf("settle raced claim: %v", err)
			}
		} else {
			lcCutoverExpectErr(t, "claim losing to freeze", claimOut.err, ErrProjectCutoverFrozen)
		}
		if _, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1)); err != nil {
			t.Fatalf("switch after barrier settled: %v", err)
		}
		_, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideLegacy, "effect-legacy-late"))
		lcCutoverExpectErr(t, "legacy claim after switch", err, ErrProjectCutoverWrongOwner)
		_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideProject, "effect-race"))
		if claimOut.err == nil {
			lcCutoverExpectErr(t, "same effect reused by project after legacy", err, ErrProjectCutoverClaimConflict)
		} else if err != nil {
			t.Fatalf("project claim after freeze-won race: %v", err)
		} else {
			dispatched["effect-race"]++
		}
		if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideProject, "effect-project-race")); err != nil {
			t.Fatalf("project claim other effect: %v", err)
		} else {
			dispatched["effect-project-race"]++
		}
		for effect, n := range dispatched {
			if n > 1 {
				t.Fatalf("effect %s dispatched %d times", effect, n)
			}
		}
	})

	t.Run("多领取与冻结并发且同效果并发只派一次", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		co := e.co()
		const claimCount = 6
		gate := newLcCutoverGate(claimCount + 1)
		outs := make([]lcCutoverClaimOutcome, claimCount)
		var freezeOut lcCutoverTransitionOutcome
		for i := 0; i < claimCount; i++ {
			idx := i
			gate.run(func() {
				effect := "effect-batch-" + string(rune('a'+idx))
				outs[idx].claim, outs[idx].err = co.ClaimExecution(e.ctx,
					e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, effect))
			})
		}
		gate.run(func() {
			freezeOut.state, freezeOut.err = co.Freeze(e.ctx, e.req(e.binding, 0))
		})
		gate.hold()
		if freezeOut.err != nil {
			t.Fatalf("freeze barrier: %v", freezeOut.err)
		}
		dispatched := map[string]int{}
		frozenRows := 0
		for i, out := range outs {
			effect := "effect-batch-" + string(rune('a'+i))
			if out.err == nil {
				if out.claim.EffectID != effect || out.claim.Side != ProjectCutoverSideLegacy {
					t.Fatalf("successful claim %d = %+v", i, out.claim)
				}
				dispatched[effect]++
				frozenRows++
			} else {
				lcCutoverExpectErr(t, "claim losing to freeze "+effect, out.err, ErrProjectCutoverFrozen)
			}
		}
		state, err := co.CurrentOwner(e.ctx, e.query(e.binding))
		if err != nil || state.Generation != 1 || state.UnresolvedClaims != frozenRows {
			t.Fatalf("state after concurrent claims/freeze = %+v err=%v, claims=%d", state, err, frozenRows)
		}
		if frozenRows > 0 {
			_, err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
			lcCutoverExpectErr(t, "switch with raced claims", err, ErrProjectCutoverPendingEffects)
		}
		for i := 0; i < claimCount; i++ {
			effect := "effect-batch-" + string(rune('a'+i))
			if outs[i].err == nil {
				if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, effect,
					ProjectCutoverOutcomeResolved, `{"receipt":"batch"}`, "")); err != nil {
					t.Fatalf("settle %s: %v", effect, err)
				}
			}
		}
		if _, err := co.SwitchToProject(e.ctx, e.req(e.binding, 1)); err != nil {
			t.Fatalf("switch after settling batch: %v", err)
		}
		// 同效果 4 个并发 project 领取：1 个首次派发 + 3 个重放。
		gate = newLcCutoverGate(4)
		dup := make([]lcCutoverClaimOutcome, 4)
		for i := 0; i < 4; i++ {
			idx := i
			gate.run(func() {
				dup[idx].claim, dup[idx].err = co.ClaimExecution(e.ctx,
					e.claimReq(e.binding, 2, ProjectCutoverSideProject, "effect-project-dup"))
			})
		}
		gate.hold()
		firsts := 0
		for i, out := range dup {
			if out.err != nil {
				t.Fatalf("dup claim %d err=%v", i, out.err)
			}
			if out.claim.Side != ProjectCutoverSideProject || out.claim.Generation != 2 {
				t.Fatalf("dup claim %d = %+v", i, out.claim)
			}
			if !out.claim.Replayed {
				firsts++
			}
		}
		if firsts != 1 {
			t.Fatalf("same effect concurrent first claims = %d, want exactly 1", firsts)
		}
		if n := lcCutoverRowCount(t, e.store,
			`SELECT COUNT(*) FROM project_task_cutover_claims WHERE effect_id = ?`, "effect-project-dup"); n != 1 {
			t.Fatalf("dup claim rows = %d, want 1", n)
		}
		dispatched["effect-project-dup"]++
		for effect, n := range dispatched {
			if n > 1 {
				t.Fatalf("effect %s dispatched %d times", effect, n)
			}
		}
		_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, ProjectCutoverSideLegacy, "effect-legacy-after-batch"))
		lcCutoverExpectErr(t, "legacy after batch switch", err, ErrProjectCutoverWrongOwner)
	})

	t.Run("并发切换与回退只有一边生效", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		co := e.co()
		if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-switch")); err != nil {
			t.Fatal(err)
		}
		if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-switch",
			ProjectCutoverOutcomeResolved, `{"receipt":"ok"}`, "")); err != nil {
			t.Fatal(err)
		}
		if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
			t.Fatal(err)
		}
		gate := newLcCutoverGate(2)
		var switchOut, rollbackOut lcCutoverTransitionOutcome
		gate.run(func() {
			switchOut.state, switchOut.err = co.SwitchToProject(e.ctx, e.req(e.binding, 1))
		})
		gate.run(func() {
			rollbackOut.state, rollbackOut.err = co.RollbackToLegacy(e.ctx, e.req(e.binding, 1))
		})
		gate.hold()
		okCount := 0
		var winner ProjectCutoverSide
		if switchOut.err == nil {
			okCount++
			winner = ProjectCutoverSideProject
			if switchOut.state.Generation != 2 || switchOut.state.Phase != ProjectCutoverPhaseActive {
				t.Fatalf("switch winner state = %+v", switchOut.state)
			}
		} else if rollbackOut.err == nil {
			okCount++
			winner = ProjectCutoverSideLegacy
			if rollbackOut.state.Generation != 2 || rollbackOut.state.Phase != ProjectCutoverPhaseActive {
				t.Fatalf("rollback winner state = %+v", rollbackOut.state)
			}
		}
		if okCount != 1 {
			t.Fatalf("switch/rollback winners = %d, switch=%v rollback=%v", okCount, switchOut.err, rollbackOut.err)
		}
		loserErr := switchOut.err
		if rollbackOut.err == nil {
			loserErr = switchOut.err
		} else {
			loserErr = rollbackOut.err
		}
		if !isCutoverNotFrozenOrConflict(loserErr) {
			t.Fatalf("loser transition err = %v, want not-frozen or generation conflict", loserErr)
		}
		state, err := co.CurrentOwner(e.ctx, e.query(e.binding))
		if err != nil || state.Owner != winner || state.Generation != 2 || state.Phase != ProjectCutoverPhaseActive {
			t.Fatalf("final state = %+v err=%v, want owner %s", state, err, winner)
		}
		loserSide := ProjectCutoverSideLegacy
		if winner == ProjectCutoverSideLegacy {
			loserSide = ProjectCutoverSideProject
		}
		_, err = co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, loserSide, "effect-loser"))
		lcCutoverExpectErr(t, "loser side claim", err, ErrProjectCutoverWrongOwner)
		if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 2, winner, "effect-winner")); err != nil {
			t.Fatalf("winner side claim: %v", err)
		}
	})

	t.Run("换绑屏障旧绑定同效果不得错派", func(t *testing.T) {
		e := lcCutoverNewEnv(t).setup(StatusPending)
		co := e.co()
		if _, err := co.ClaimExecution(e.ctx, e.claimReq(e.binding, 0, ProjectCutoverSideLegacy, "effect-pre")); err != nil {
			t.Fatal(err)
		}
		if _, err := co.SettleExecution(e.ctx, e.settleReq(ProjectCutoverSideLegacy, "effect-pre",
			ProjectCutoverOutcomeResolved, `{"receipt":"pre"}`, "")); err != nil {
			t.Fatal(err)
		}
		if _, err := co.Freeze(e.ctx, e.req(e.binding, 0)); err != nil {
			t.Fatal(err)
		}
		next := lcCutoverBindingVariant(e.root.ID, lcCutoverTaskID, "task-cut-target",
			lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, 2)
		lcCutoverRebind(t, e.store, e.binding, next)
		if _, err := co.Freeze(e.ctx, e.req(next, 1)); err != nil {
			t.Fatalf("re-anchor freeze: %v", err)
		}
		if _, err := co.SwitchToProject(e.ctx, e.req(next, 2)); err != nil {
			t.Fatalf("switch new binding: %v", err)
		}

		gate := newLcCutoverGate(2)
		outcomes := make([]lcCutoverClaimOutcome, 2)
		gate.run(func() {
			outcomes[0].claim, outcomes[0].err = co.ClaimExecution(e.ctx,
				e.claimReq(e.binding, 3, ProjectCutoverSideProject, "effect-after-rebind"))
		})
		gate.run(func() {
			outcomes[1].claim, outcomes[1].err = co.ClaimExecution(e.ctx,
				e.claimReq(next, 3, ProjectCutoverSideProject, "effect-after-rebind"))
		})
		gate.hold()
		lcCutoverExpectErr(t, "old binding same effect", outcomes[0].err, ErrProjectCutoverTargetMismatch)
		if outcomes[1].err != nil {
			t.Fatalf("new binding claim: %v", outcomes[1].err)
		}
		claim := outcomes[1].claim
		if claim.BindingRevision != 2 || claim.BindingHash != projectCutoverBindingDigest(next) ||
			claim.BindingHash == projectCutoverBindingDigest(e.binding) {
			t.Fatalf("claim bound to wrong target: %+v", claim)
		}
		if n := lcCutoverRowCount(t, e.store,
			`SELECT COUNT(*) FROM project_task_cutover_claims WHERE effect_id = ?`, "effect-after-rebind"); n != 1 {
			t.Fatalf("rebind raced claim rows = %d, want 1", n)
		}
		state, err := co.CurrentOwner(e.ctx, e.query(next))
		if err != nil || state.Binding != next || state.Owner != ProjectCutoverSideProject || state.Generation != 3 {
			t.Fatalf("state after rebind race = %+v err=%v", state, err)
		}
	})
}

func isCutoverNotFrozenOrConflict(err error) bool {
	return errors.Is(err, ErrProjectCutoverNotFrozen) || errors.Is(err, ErrProjectCutoverGenerationConflict)
}
