package mindfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Project Router 第十四批本机单任务试点隔离验证（G-WTQ）：同一临时库、同一
// 根、同一任务与绑定上走真实入口完成整条往返 —— 旧方执行 → 冻结拒绝新派发 →
// 项目方唯一启动拿真实 Run ID → 原 Run 结算交付到项目收件 → 冻结按原收据结清
// → 回退，并跨重开库验证重放不新增 Run、不双投。收到不等于处理。

func TestLCProjectPilotRoundtrip(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	task := lcCutoverTaskID
	ctx := context.Background()
	pilotLegacy := func(id string, a RouterAction) error {
		act, err := f.svc.ActivityServiceForRoot(f.root)
		if err != nil {
			t.Fatal(err)
		}
		return act.ApplyRouteActions(ctx, pilotExec(f).legacyDecision(id, a))
	}

	// 1) 旧方执行：真实 ApplyRouteActions 入口产生真实 Run 与已结清认领。
	legacyAction := lcExecRunAction(0, "pilot-legacy-work")
	if err := pilotLegacy("dec-pilot-legacy", legacyAction); err != nil {
		t.Fatalf("legacy pilot action: %v", err)
	}
	runs, err := f.e.store.ListRunflowsForTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs after legacy execution = %d, want 1", len(runs))
	}
	legacyRunID := runs[0].ID
	// 同一入口重放已结清的旧方决定：不新增 Run。
	if err := pilotLegacy("dec-pilot-legacy", legacyAction); err != nil {
		t.Fatalf("legacy replay: %v", err)
	}
	if n := pilotExec(f).runCount(); n != 1 {
		t.Fatalf("legacy replay created runs: %d, want 1", n)
	}

	// 旧方执行结算完成后才允许冻结切换（在途 Run 会被切换挡下）。
	pilotWaitRun(t, f, legacyRunID)

	// 2) 冻结旧方：两侧新派发都被拒绝，只读仍可用。
	frozen := f.freeze(task, 0)
	if frozen.Phase != ProjectCutoverPhaseFrozen || frozen.Generation != 1 {
		t.Fatalf("freeze = %+v", frozen)
	}
	pilotExec(f).seedFollowUpInstruction()
	action := pilotExec(f).seedProjectAction("dec-pilot-project", 0, "pilot-project-work")
	if _, err := pilotExec(f).projectExecutor().Execute(ctx, action); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("project execute while frozen: %v", err)
	}
	if err := pilotLegacy("dec-pilot-frozen", lcExecRunAction(0, "frozen")); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("legacy execute while frozen: %v", err)
	}
	if err := pilotLegacy("dec-pilot-silent", RouterAction{Seq: 0, Kind: RouterActionSilent}); err != nil {
		t.Fatalf("read-only silent while frozen: %v", err)
	}
	if n := pilotExec(f).runCount(); n != 1 {
		t.Fatalf("frozen dispatch created runs: %d, want 1", n)
	}

	// 3) 项目方唯一启动：真实 Run ID 与旧方不同，重放只回原收据。
	st := f.switchProject(task, frozen.Generation)
	if st.Owner != ProjectCutoverSideProject || st.Phase != ProjectCutoverPhaseActive {
		t.Fatalf("switch = %+v", st)
	}
	exec := pilotExec(f).projectExecutor()
	first, err := exec.Execute(ctx, action)
	if err != nil || first.Status != ProjectActionExecutionStarted || first.RunID == "" {
		t.Fatalf("project execute = %+v err=%v", first, err)
	}
	if first.RunID == legacyRunID {
		t.Fatalf("project run %q reused legacy run id", first.RunID)
	}
	pilotWaitRun(t, f, first.RunID)
	f.restart()
	replay, err := pilotExec(f).projectExecutor().Execute(ctx, action)
	if err != nil || replay.RunID != first.RunID || replay.EvidenceJSON != first.EvidenceJSON {
		t.Fatalf("project replay = %+v err=%v, want original receipt %+v", replay, err, first)
	}
	if n := pilotExec(f).runCount(); n != 2 {
		t.Fatalf("runs after project launch + replay = %d, want 2", n)
	}

	// 4) 原 Run 结算交付到项目收件：只到「已收到」，不调模型。
	f.advance(time.Minute)
	f.sweepOK()
	req := f.requestFor(task)
	if req == "" {
		t.Fatal("run settlement produced no inbox request")
	}
	if r := f.receipt(req); r.State != ProjectInboxReceived {
		t.Fatalf("receipt after settlement = %+v, want received", r)
	}
	if f.agent.calls.Load() != 0 || len(f.extern) != 0 || len(f.messages()) != 1 {
		t.Fatalf("settlement delivery leaked: calls=%d extern=%d msgs=%d",
			f.agent.calls.Load(), len(f.extern), len(f.messages()))
	}

	pilotCheckRunEvidence(t, f, req, first.RunID)
	// 5) 冻结时按原收据结清：收到未处理保持阻塞，处理后按原认领结清。
	frozen2 := f.freeze(task, st.Generation)
	if frozen2.Generation != 3 || frozen2.UnresolvedClaims != 1 {
		t.Fatalf("freeze with in-flight inbox = %+v", frozen2)
	}
	f.restart()
	f.advance(time.Minute)
	f.sweepOK()
	lcWakeDrainExpectBlocked(t, f, task, frozen2.Generation, req, 0)

	f.process(req)
	if f.agent.calls.Load() != 1 || f.receipt(req).State != ProjectInboxProcessed {
		t.Fatalf("processed: receipt=%+v calls=%d", f.receipt(req), f.agent.calls.Load())
	}

	// 6) 重开库：原认领按收据结清，扫尾不重投。
	f.restart()
	f.advance(time.Minute)
	f.sweepOK()
	claim, ok := f.claimFor(task, req)
	if !ok || claim.state != ProjectCutoverClaimResolved ||
		claim.side != ProjectCutoverSideProject || claim.gen != 2 {
		t.Fatalf("drained claim = %+v ok=%t", claim, ok)
	}
	if state := lcWakeDrainState(t, f, task); state.UnresolvedClaims != 0 {
		t.Fatalf("unresolved claims after drain = %d", state.UnresolvedClaims)
	}
	wakes := f.wakes(task)
	if len(wakes) != 1 || wakes[0].status != "done" || wakes[0].request != req {
		t.Fatalf("wakes after drain = %+v", wakes)
	}
	if len(f.extern) != 0 || f.agent.calls.Load() != 1 || len(f.messages()) != 1 {
		t.Fatalf("drain replay delivered: extern=%d calls=%d msgs=%d",
			len(f.extern), f.agent.calls.Load(), len(f.messages()))
	}

	// 7) 回退旧方：旧决定重放不新增 Run，项目方入口被拒。
	st = f.rollbackLegacy(task, frozen2.Generation)
	if st.Owner != ProjectCutoverSideLegacy || st.Phase != ProjectCutoverPhaseActive {
		t.Fatalf("rollback = %+v", st)
	}
	if err := pilotLegacy("dec-pilot-legacy", legacyAction); !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("legacy replay after rollback: %v, want claim conflict", err)
	}
	if _, err := pilotExec(f).projectExecutor().Execute(ctx, action); !errors.Is(err, ErrProjectCutoverWrongOwner) {
		t.Fatalf("project execute after rollback: %v, want wrong owner", err)
	}
	if n := pilotExec(f).runCount(); n != 2 {
		t.Fatalf("rollback replay created runs: %d, want 2", n)
	}

	// 8) 重开库后重放同样不新增 Run、不双投，归属保持旧方。
	f.restart()
	f.advance(time.Minute)
	f.sweepOK()
	if err := pilotLegacy("dec-pilot-legacy", legacyAction); !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("legacy replay after restart: %v, want claim conflict", err)
	}
	if state := lcWakeDrainState(t, f, task); state.Owner != ProjectCutoverSideLegacy ||
		state.UnresolvedClaims != 0 {
		t.Fatalf("state after restart = %+v", state)
	}
	if n := pilotExec(f).runCount(); n != 2 {
		t.Fatalf("restart replay created runs: %d, want 2", n)
	}
	if len(f.extern) != 0 || f.agent.calls.Load() != 1 || len(f.messages()) != 1 {
		t.Fatalf("post-restart replay delivered: extern=%d calls=%d msgs=%d",
			len(f.extern), f.agent.calls.Load(), len(f.messages()))
	}
}
