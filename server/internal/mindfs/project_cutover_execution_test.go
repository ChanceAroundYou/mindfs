package mindfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLCProjectCutoverExecution(t *testing.T) {
	t.Run("错方与冻结不执行且只读和停止保持可用", lcExecTestWrongOwnerAndFrozen)
	t.Run("未决认领阻止切换且重启后仍不解封", lcExecTestUnresolvedBlocksSwitchAndRestart)
	t.Run("切换前后同一工作仅执行一次并支持回退和重启重放", lcExecTestCrossSideOnceRollbackRestart)
	t.Run("核对真实Run归属与图摘要", lcExecTestRunEvidenceVerification)
	t.Run("隔离库屏障阻止在途认领切换", lcExecTestBarrierBlocksSwitch)
}

func lcExecTestWrongOwnerAndFrozen(t *testing.T) {
	e := lcNewExecEnv(t)
	ctx := context.Background()
	action := e.seedProjectAction("dec-wrong", 0, "wrong-owner")
	exec := e.projectExecutor()

	_, err := exec.Execute(ctx, action)
	lcCutoverExpectErr(t, "project execute before switch", err, ErrProjectCutoverWrongOwner)
	if runs := e.runCount(); runs != 0 {
		t.Fatalf("wrong owner created %d runs, want 0", runs)
	}
	ev, err := exec.Lookup(ctx, action.ActionID)
	if err != nil || ev.State != ProjectActionExecutionNotFound {
		t.Fatalf("lookup while not started = %+v err=%v", ev, err)
	}

	e.freezeOnly()
	_, err = exec.Execute(ctx, action)
	lcCutoverExpectErr(t, "project execute frozen", err, ErrProjectCutoverFrozen)
	err = e.applyLegacy("dec-legacy-frozen", lcExecRunAction(0, "frozen"))
	lcCutoverExpectErr(t, "legacy execute frozen", err, ErrProjectCutoverFrozen)
	if runs := e.runCount(); runs != 0 {
		t.Fatalf("frozen execution created %d runs, want 0", runs)
	}
	if _, err := exec.Lookup(ctx, action.ActionID); err != nil {
		t.Fatalf("read-only lookup must stay available while frozen: %v", err)
	}
	if err := e.applyLegacy("dec-silent", RouterAction{Seq: 0, Kind: RouterActionSilent}); err != nil {
		t.Fatalf("read-only silent action blocked while frozen: %v", err)
	}
	act, err := e.svc.ActivityServiceForRoot(e.rootID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	stopErr := act.ApplyRouteActions(ctx, e.legacyDecision("dec-stop", RouterAction{
		Seq: 1, Kind: RouterActionPauseTask, Body: "user stop",
	}))
	if errors.Is(stopErr, ErrProjectCutoverFrozen) || errors.Is(stopErr, ErrProjectCutoverWrongOwner) {
		t.Fatalf("explicit stop blocked by cutover: %v", stopErr)
	}
}

func lcExecTestUnresolvedBlocksSwitchAndRestart(t *testing.T) {
	e := lcNewExecEnv(t)
	ctx := context.Background()
	bad := RouterAction{Seq: 0, Kind: RouterActionRunWorkflow}
	if err := e.applyLegacy("dec-unresolved", bad); err == nil {
		t.Fatal("expected legacy action failure after claim")
	}
	effectID := lcExecEffectID(e, "dec-unresolved", 0)
	if state := e.claimState(effectID); state != string(ProjectCutoverClaimUnknown) {
		t.Fatalf("claim state = %q, want unknown", state)
	}
	if runs := e.runCount(); runs != 0 {
		t.Fatalf("failed action created %d runs, want 0", runs)
	}
	err := e.applyLegacy("dec-unresolved", bad)
	lcCutoverExpectErr(t, "replay unresolved claim", err, ErrProjectCutoverPendingEffects)
	if runs := e.runCount(); runs != 0 {
		t.Fatalf("unresolved replay created %d runs, want 0", runs)
	}
	frozen := e.freezeOnly()
	req := ProjectCutoverRequest{
		RootID: e.rootID, TaskID: e.taskID, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation,
	}
	_, err = e.store.ProjectCutover().SwitchToProject(ctx, req)
	lcCutoverExpectErr(t, "switch with unresolved claim", err, ErrProjectCutoverPendingEffects)
	err = e.applyLegacy("dec-unresolved", bad)
	lcCutoverExpectErr(t, "replay while frozen", err, ErrProjectCutoverFrozen)
	if runs := e.runCount(); runs != 0 {
		t.Fatalf("frozen replay created %d runs, want 0", runs)
	}

	e.reopen()
	state := e.cutoverState()
	if state.Phase != ProjectCutoverPhaseFrozen || state.UnresolvedClaims != 1 {
		t.Fatalf("state after restart = %+v, want frozen with 1 unresolved", state)
	}
	req.Binding, req.ExpectedGeneration = state.Binding, state.Generation
	_, err = e.store.ProjectCutover().SwitchToProject(ctx, req)
	lcCutoverExpectErr(t, "switch after restart still blocked", err, ErrProjectCutoverPendingEffects)
	err = e.applyLegacy("dec-unresolved", bad)
	lcCutoverExpectErr(t, "replay after restart still frozen", err, ErrProjectCutoverFrozen)
}

func lcExecTestCrossSideOnceRollbackRestart(t *testing.T) {
	e := lcNewExecEnv(t)
	ctx := context.Background()
	decisionID := "dec-shared"
	shared := lcExecRunAction(0, "shared-work")
	if err := e.applyLegacy(decisionID, shared); err != nil {
		t.Fatalf("legacy shared action: %v", err)
	}
	if err := e.applyLegacy(decisionID, shared); err != nil {
		t.Fatalf("legacy resolved replay: %v", err)
	}
	if runs := e.runCount(); runs != 1 {
		t.Fatalf("runs after legacy start + replay = %d, want 1", runs)
	}
	projectAction := e.seedProjectAction(decisionID, 0, "project-graph")
	exec := e.projectExecutor()
	e.finishRuns()
	if state := e.transitionTo(ProjectCutoverSideProject); state.Owner != ProjectCutoverSideProject || state.Generation != 2 {
		t.Fatalf("switched state = %+v", state)
	}
	if _, err := exec.Execute(ctx, projectAction); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("new work without a task instruction: %v", err)
	}
	// A genuine follow-up permits a new stage but cannot make the previously
	// completed effect reusable on another side. Rejecting the collision must
	// leave this instruction available to the next distinct action.
	e.seedFollowUpInstruction()
	if _, err := exec.Execute(ctx, projectAction); !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("same logical work on project side err = %v, want claim conflict", err)
	}
	if runs := e.runCount(); runs != 1 {
		t.Fatalf("same logical work executed twice: runs=%d", runs)
	}
	if err := e.applyLegacy("dec-legacy-late", lcExecRunAction(1, "late")); !errors.Is(err, ErrProjectCutoverWrongOwner) {
		t.Fatalf("legacy after switch err = %v, want wrong owner", err)
	}

	projectTwo := e.seedProjectAction("dec-project-2", 0, "project-two")
	first, err := exec.Execute(ctx, projectTwo)
	if err != nil || first.Status != ProjectActionExecutionStarted || first.RunID == "" {
		t.Fatalf("project execute = %+v err=%v", first, err)
	}
	replay, err := exec.Execute(ctx, projectTwo)
	if err != nil || replay.RunID != first.RunID || replay.EvidenceJSON != first.EvidenceJSON {
		t.Fatalf("project replay = %+v err=%v, want original receipt %+v", replay, err, first)
	}
	if runs := e.runCount(); runs != 2 {
		t.Fatalf("runs after project execute+replay = %d, want 2", runs)
	}
	ev, err := exec.Lookup(ctx, projectTwo.ActionID)
	if err != nil || ev.State != ProjectActionExecutionStarted || ev.RunID != first.RunID {
		t.Fatalf("project lookup = %+v err=%v", ev, err)
	}

	e.finishRuns()
	if state := e.transitionTo(ProjectCutoverSideLegacy); state.Owner != ProjectCutoverSideLegacy || state.Generation != 4 {
		t.Fatalf("rollback state = %+v", state)
	}
	if _, err := exec.Execute(ctx, projectTwo); !errors.Is(err, ErrProjectCutoverWrongOwner) {
		t.Fatalf("project after rollback err = %v, want wrong owner", err)
	}
	if err := e.applyLegacy(decisionID, shared); !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("legacy old effect after rollback err = %v, want claim conflict", err)
	}
	afterRollback := lcExecRunAction(0, "legacy-after-rollback")
	if err := e.applyLegacy("dec-legacy-2", afterRollback); err != nil {
		t.Fatalf("legacy after rollback: %v", err)
	}
	if runs := e.runCount(); runs != 3 {
		t.Fatalf("runs after rollback execution = %d, want 3", runs)
	}

	e.finishRuns()
	e.reopen()
	state := e.cutoverState()
	if state.Owner != ProjectCutoverSideLegacy || state.Phase != ProjectCutoverPhaseActive || state.Generation != 4 {
		t.Fatalf("state after restart = %+v, want legacy active gen 4", state)
	}
	if err := e.applyLegacy("dec-legacy-2", afterRollback); err != nil {
		t.Fatalf("resolved replay after restart: %v", err)
	}
	if runs := e.runCount(); runs != 3 {
		t.Fatalf("restart replay created duplicate run: runs=%d", runs)
	}
	e.freezeOnly()
	e.reopen()
	if err := e.applyLegacy("dec-frozen-again", lcExecRunAction(0, "frozen")); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("frozen state after restart err = %v, want frozen", err)
	}
	if state := e.cutoverState(); state.Phase != ProjectCutoverPhaseFrozen {
		t.Fatalf("frozen phase lost after restart: %+v", state)
	}
}

func lcExecTestRunEvidenceVerification(t *testing.T) {
	t.Run("foreign run ownership rejected", func(t *testing.T) {
		e := lcNewExecEnv(t)
		ctx := context.Background()
		e.transitionTo(ProjectCutoverSideProject)
		action := e.seedProjectAction("dec-foreign", 0, "verify")
		foreignRunID := routeLaunchRunID(action.ActionID, 0)
		if _, err := e.store.CreateTask(ctx, Task{
			ID: "task-foreign", RootID: e.rootID, Status: StatusPending, WorktreeRootID: e.rootID,
		}, TaskEvent{ID: "ev-foreign", TaskID: "task-foreign", Type: "created"}); err != nil {
			t.Fatalf("create foreign task: %v", err)
		}
		lcCutoverAddRun(t, e.store, "task-foreign", foreignRunID, RunflowNodeSuccess)
		exec := e.projectExecutor()
		if _, err := exec.Execute(ctx, action); !errors.Is(err, ErrProjectCutoverEvidenceMissing) {
			t.Fatalf("foreign run err = %v, want evidence missing", err)
		}
		effectID := lcExecEffectID(e, "dec-foreign", 0)
		if state := e.claimState(effectID); state != string(ProjectCutoverClaimUnknown) {
			t.Fatalf("claim state = %q, want unknown", state)
		}
		if _, err := exec.Execute(ctx, action); !errors.Is(err, ErrProjectCutoverPendingEffects) {
			t.Fatalf("unresolved project replay err = %v, want pending", err)
		}
		frozen := e.freezeOnly()
		_, err := e.store.ProjectCutover().SwitchToProject(ctx, ProjectCutoverRequest{
			RootID: e.rootID, TaskID: e.taskID, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation,
		})
		lcCutoverExpectErr(t, "switch with foreign-run unknown", err, ErrProjectCutoverPendingEffects)
	})
	t.Run("graph digest mismatch rejected", func(t *testing.T) {
		e := lcNewExecEnv(t)
		ctx := context.Background()
		e.transitionTo(ProjectCutoverSideProject)
		action := e.seedProjectAction("dec-digest", 0, "expected-graph")
		runID := routeLaunchRunID(action.ActionID, 0)
		lcCutoverAddRun(t, e.store, e.taskID, runID, RunflowNodeSuccess)
		exec := e.projectExecutor()
		if _, err := exec.Execute(ctx, action); !errors.Is(err, ErrProjectCutoverEvidenceMissing) {
			t.Fatalf("digest mismatch err = %v, want evidence missing", err)
		}
		if state := e.claimState(lcExecEffectID(e, "dec-digest", 0)); state != string(ProjectCutoverClaimUnknown) {
			t.Fatalf("claim state = %q, want unknown", state)
		}
	})
}

func lcExecTestBarrierBlocksSwitch(t *testing.T) {
	e := lcNewExecEnv(t)
	ctx := context.Background()
	act := NewActivityService(e.store, nil, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	act.SetBranchResolver(func(ctx context.Context, task Task, graph WorkflowDefinition) (string, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return "", nil
	})
	done := make(chan error, 1)
	go func() {
		done <- act.ApplyRouteActions(ctx, e.legacyDecision("dec-barrier", lcExecRunAction(0, "barrier")))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("legacy action did not reach branch barrier")
	}
	frozen := e.freezeOnly()
	req := ProjectCutoverRequest{
		RootID: e.rootID, TaskID: e.taskID, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation,
	}
	if _, err := e.store.ProjectCutover().SwitchToProject(ctx, req); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("switch during in-flight claim err = %v, want pending effects", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("legacy barrier action: %v", err)
	}
	if runs := e.runCount(); runs != 1 {
		t.Fatalf("runs after barrier action = %d, want 1", runs)
	}
	e.finishRuns()
	if _, err := e.store.ProjectCutover().SwitchToProject(ctx, req); err != nil {
		t.Fatalf("switch after claim resolved: %v", err)
	}
}
