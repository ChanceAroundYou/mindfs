package kanban

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lcSubmitOutcome struct {
	res ProjectActionSubmitResult
	err error
}

// TestLCProjectActionSubmit 覆盖 3b/4b 独立动作提交：单动作立即取得执行回执、
// 待批不阻塞独立动作、取消/撤销无新副作用、必填检查回调在有副作用前复核、
// recorded 不等于启动、外部结果未知不盲目重派、#265 丢回执按同号查到原 Run、
// 同号异图/异目标拒绝。隔离临时库与假执行端，不接旧收集器与生产入口。
func TestLCProjectActionSubmit(t *testing.T) {
	t.Run("receipt is available while router turn remains blocked", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		submitter := NewProjectActionSubmitter(store, executor)
		req := lcSubmitRequest("dec-a", 0, "task-a", "graph-a")
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseRouter := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseRouter()
		outCh := make(chan lcSubmitOutcome, 1)
		routerDone := make(chan struct{})
		go func() {
			defer close(routerDone)
			res, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
			outCh <- lcSubmitOutcome{res: res, err: err}
			<-release // 假 Router 提交 A 后仍阻塞在下一步
		}()
		var out lcSubmitOutcome
		select {
		case out = <-outCh:
		case <-time.After(3 * time.Second):
			t.Fatal("submit did not return while Router turn stayed blocked")
		}
		if out.err != nil {
			t.Fatalf("Submit A: %v", out.err)
		}
		if !out.res.Started || out.res.State != ProjectActionSubmitStarted || out.res.RunID == "" {
			t.Fatalf("result A = %+v, want started with actual run id", out.res)
		}
		if out.res.ResubmitSuggested {
			t.Fatalf("started action still suggests resubmit: %+v", out.res)
		}
		select {
		case <-routerDone:
			t.Fatal("fake Router turn was expected to remain blocked")
		default:
		}
		inspected, err := submitter.Inspect(context.Background(), out.res.ActionID)
		if err != nil {
			t.Fatalf("Inspect A: %v", err)
		}
		if inspected.State != ProjectActionSubmitStarted || inspected.RunID != out.res.RunID || inspected.ResubmitSuggested {
			t.Fatalf("Inspect A = %+v, want started run %s without resubmit", inspected, out.res.RunID)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("execute calls = %d, want 1", executor.executeCount())
		}
		releaseRouter()
		<-routerDone
		lcClaimRequireNoLocks(t)
	})

	t.Run("pending approval does not block independent action", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		submitter := NewProjectActionSubmitter(store, executor)
		approval := make(chan struct{})
		entered := make(chan struct{}, 1)
		gate := lcSubmitAllowGate()
		gate.Authorize = func(ctx context.Context, action ProjectAction) error {
			if action.DecisionID != "dec-b" {
				return nil
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-approval:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		bCh := make(chan lcSubmitOutcome, 1)
		go func() {
			res, err := submitter.Submit(context.Background(), lcSubmitRequest("dec-b", 0, "task-b", "graph-b"), ProjectActionSubmitOptions{Gate: gate})
			bCh <- lcSubmitOutcome{res: res, err: err}
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("pending action B never reached approval gate")
		}
		select {
		case out := <-bCh:
			t.Fatalf("B completed before approval: %+v err=%v", out.res, out.err)
		default:
		}
		cRes, err := submitter.Submit(context.Background(), lcSubmitRequest("dec-c", 0, "task-c", "graph-c"), ProjectActionSubmitOptions{Gate: gate})
		if err != nil {
			t.Fatalf("independent C: %v", err)
		}
		if !cRes.Started || cRes.RunID == "" {
			t.Fatalf("independent C result = %+v, want started", cRes)
		}
		select {
		case out := <-bCh:
			t.Fatalf("B completed while still awaiting approval: %+v err=%v", out.res, out.err)
		default:
		}
		close(approval)
		var bOut lcSubmitOutcome
		select {
		case bOut = <-bCh:
		case <-time.After(2 * time.Second):
			t.Fatal("B did not finish after approval")
		}
		if bOut.err != nil || !bOut.res.Started {
			t.Fatalf("B after approval = %+v err=%v, want started", bOut.res, bOut.err)
		}
		if executor.executeCount() != 2 {
			t.Fatalf("execute calls = %d, want 2", executor.executeCount())
		}
		lcClaimRequireNoLocks(t)
	})

	t.Run("cancel and revoke leave old requests without new side effects", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		submitter := NewProjectActionSubmitter(store, executor)

		entered := make(chan struct{}, 1)
		gateCancel := lcSubmitAllowGate()
		gateCancel.Authorize = func(ctx context.Context, action ProjectAction) error {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := submitter.Submit(ctx, lcSubmitRequest("dec-cancel", 0, "task-cancel", "graph-cancel"), ProjectActionSubmitOptions{Gate: gateCancel})
			errCh <- err
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("cancelled request never reached gate")
		}
		cancel()
		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled submit err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cancelled submit did not return")
		}
		if executor.executeCount() != 0 {
			t.Fatalf("cancelled request executed externally: calls=%d", executor.executeCount())
		}

		var revoked atomic.Bool
		gateRevoke := lcSubmitAllowGate()
		gateRevoke.Revoked = func(context.Context, ProjectAction) (bool, error) { return revoked.Load(), nil }
		reqA := lcSubmitRequest("dec-revoke", 0, "task-revoke", "graph-revoke")
		resA, err := submitter.Submit(context.Background(), reqA, ProjectActionSubmitOptions{Gate: gateRevoke})
		if err != nil || !resA.Started {
			t.Fatalf("initial A = %+v err=%v, want started", resA, err)
		}
		revoked.Store(true)
		_, err = submitter.Submit(context.Background(), reqA, ProjectActionSubmitOptions{Gate: gateRevoke})
		if !errors.Is(err, ErrProjectActionSubmitRevoked) {
			t.Fatalf("revoked replay err = %v, want revoked", err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("revoked replay caused new side effect: calls=%d", executor.executeCount())
		}
		inspected, err := submitter.Inspect(context.Background(), resA.ActionID)
		if err != nil || inspected.State != ProjectActionSubmitStarted || inspected.RunID != resA.RunID {
			t.Fatalf("read-only Inspect after revoke = %+v err=%v, want original run %s", inspected, err, resA.RunID)
		}

		var checks atomic.Int32
		gateRecheck := lcSubmitAllowGate()
		gateRecheck.Revoked = func(context.Context, ProjectAction) (bool, error) { return checks.Add(1) > 1, nil }
		_, err = submitter.Submit(context.Background(), lcSubmitRequest("dec-recheck", 0, "task-recheck", "graph-recheck"), ProjectActionSubmitOptions{Gate: gateRecheck})
		if !errors.Is(err, ErrProjectActionSubmitRevoked) {
			t.Fatalf("revocation between precheck and side effect err = %v, want revoked", err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("revocation recheck still caused side effect: calls=%d", executor.executeCount())
		}
		lcClaimRequireNoLocks(t)
	})

	t.Run("required callbacks reject before side effects", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		submitter := NewProjectActionSubmitter(store, executor)
		denyErr := errors.New("custom deny")
		dependencyErr := errors.New("dependency unmet")
		revokeCheckErr := errors.New("revoke lookup failed")
		withAuth := func(fn func(context.Context, ProjectAction) error) ProjectActionSubmitGate {
			g := lcSubmitAllowGate()
			g.Authorize = fn
			return g
		}
		withDeps := func(fn func(context.Context, ProjectAction) error) ProjectActionSubmitGate {
			g := lcSubmitAllowGate()
			g.Dependencies = fn
			return g
		}
		withRevoked := func(fn func(context.Context, ProjectAction) (bool, error)) ProjectActionSubmitGate {
			g := lcSubmitAllowGate()
			g.Revoked = fn
			return g
		}
		missingAuth := lcSubmitAllowGate()
		missingAuth.Authorize = nil
		missingDeps := lcSubmitAllowGate()
		missingDeps.Dependencies = nil
		missingRevoked := lcSubmitAllowGate()
		missingRevoked.Revoked = nil
		cases := []struct {
			name string
			gate ProjectActionSubmitGate
			want error
			also error
		}{
			{name: "missing all", gate: ProjectActionSubmitGate{}, want: ErrProjectActionSubmitGateRequired},
			{name: "missing authorize", gate: missingAuth, want: ErrProjectActionSubmitGateRequired},
			{name: "missing dependencies", gate: missingDeps, want: ErrProjectActionSubmitGateRequired},
			{name: "missing revoked", gate: missingRevoked, want: ErrProjectActionSubmitGateRequired},
			{name: "authorize error", gate: withAuth(func(context.Context, ProjectAction) error { return denyErr }), want: ErrProjectActionSubmitDenied, also: denyErr},
			{name: "dependencies error", gate: withDeps(func(context.Context, ProjectAction) error { return dependencyErr }), want: ErrProjectActionSubmitDependency, also: dependencyErr},
			{name: "revoked check error", gate: withRevoked(func(context.Context, ProjectAction) (bool, error) { return false, revokeCheckErr }), want: ErrProjectActionSubmitRevoked, also: revokeCheckErr},
			{name: "revoked true", gate: withRevoked(func(context.Context, ProjectAction) (bool, error) { return true, nil }), want: ErrProjectActionSubmitRevoked},
		}
		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := lcSubmitRequest(fmt.Sprintf("dec-gate-%d", i), 0, "task-gate", "graph-gate")
				_, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: tc.gate})
				if !errors.Is(err, tc.want) {
					t.Fatalf("Submit err = %v, want %v", err, tc.want)
				}
				if tc.also != nil && !errors.Is(err, tc.also) {
					t.Fatalf("Submit err = %v, want wrapped %v", err, tc.also)
				}
				if executor.executeCount() != 0 {
					t.Fatalf("gate failure executed externally: calls=%d", executor.executeCount())
				}
				actionID := DeriveProjectActionSubmitID(req)
				if _, err := store.ProjectRecovery().GetResponsibility(context.Background(), actionID); !errors.Is(err, ErrProjectRecoveryNotFound) {
					t.Fatalf("gate failure wrote ledger record: err=%v", err)
				}
				lcClaimRequireNoLocks(t)
			})
		}
		if _, err := submitter.Submit(context.Background(), ProjectActionSubmitRequest{}, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()}); !errors.Is(err, ErrProjectActionSubmitInvalid) {
			t.Fatalf("empty request err = %v, want invalid", err)
		}
	})

	t.Run("recorded is not started and unknown evidence refuses resubmit", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		executor.setReceiptState(ProjectActionExecutionRecorded)
		submitter := NewProjectActionSubmitter(store, executor)
		req := lcSubmitRequest("dec-recorded", 0, "task-recorded", "graph-recorded")
		res, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil {
			t.Fatalf("Submit recorded: %v", err)
		}
		if res.State != ProjectActionSubmitRecorded || !res.Recorded || res.Started || res.Processed || res.RunID != "" || res.ResubmitSuggested {
			t.Fatalf("recorded result = %+v, recorded must not be reported as started", res)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("execute calls = %d, want 1", executor.executeCount())
		}
		replay, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil || replay.State != ProjectActionSubmitRecorded || replay.Started || replay.ResubmitSuggested {
			t.Fatalf("recorded replay = %+v err=%v, want recorded without duplicate", replay, err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("recorded replay re-executed: calls=%d", executor.executeCount())
		}
		executor.setLookupErrWhenFound(errors.New("lookup unavailable"))
		_, err = submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if !errors.Is(err, ErrProjectActionSubmitUnknown) {
			t.Fatalf("unknown lookup err = %v, want unknown", err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("unknown evidence blindly re-dispatched: calls=%d", executor.executeCount())
		}
		executor.setLookupErrWhenFound(nil)
		executor.setEvidence(res.ActionID, ProjectActionExecutionEvidence{
			ActionID: res.ActionID, State: ProjectActionExecutionStarted, RunID: "run-late-1",
			EvidenceJSON: `{"action_id":"late","handled":true}`,
		})
		inspected, err := submitter.Inspect(context.Background(), res.ActionID)
		if err != nil || inspected.State != ProjectActionSubmitStarted || !inspected.Started || inspected.RunID != "run-late-1" {
			t.Fatalf("Inspect after late evidence = %+v err=%v, want started run-late-1", inspected, err)
		}
		replay, err = submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil || !replay.Started || replay.RunID != "run-late-1" || replay.ResubmitSuggested {
			t.Fatalf("replay after evidence = %+v err=%v, want started run-late-1", replay, err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("late evidence replay re-executed: calls=%d", executor.executeCount())
		}
		lcClaimRequireNoLocks(t)
	})

	t.Run("lost receipt replay finds original run without resubmit or duplicate execution", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		executor.setLoseReceipt(true)
		executor.setLookupErrWhenFound(errors.New("lookup temporarily unavailable"))
		submitter := NewProjectActionSubmitter(store, executor)
		req := lcSubmitRequest("dec-265", 1, "task-265", "graph-265")
		actionID := DeriveProjectActionSubmitID(req)
		_, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if !errors.Is(err, ErrProjectActionSubmitUnknown) {
			t.Fatalf("lost receipt err = %v, want unknown", err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("execute calls after lost receipt = %d, want 1", executor.executeCount())
		}
		if executor.lookupCount() < 2 {
			t.Fatalf("lookup calls = %d, want initial check plus reconciliation", executor.lookupCount())
		}
		executor.setLookupErrWhenFound(nil)
		replay, err := submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil {
			t.Fatalf("replay after lost receipt: %v", err)
		}
		if replay.ActionID != actionID || replay.State != ProjectActionSubmitStarted || !replay.Started ||
			replay.RunID != "run-fake-1" || replay.ResubmitSuggested {
			t.Fatalf("replay = %+v, want original run-fake-1 without resubmit suggestion", replay)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("lost receipt replay duplicated execution: calls=%d", executor.executeCount())
		}
		inspected, err := submitter.Inspect(context.Background(), actionID)
		if err != nil || inspected.State != ProjectActionSubmitStarted || inspected.RunID != "run-fake-1" || inspected.ResubmitSuggested {
			t.Fatalf("Inspect after replay = %+v err=%v, want original run-fake-1", inspected, err)
		}
		executor.setEvidence(actionID, ProjectActionExecutionEvidence{
			ActionID: actionID, State: ProjectActionExecutionProcessed, RunID: "run-fake-1",
			EvidenceJSON: `{"action_id":"dec-265","run_id":"run-fake-1","handled":true}`,
		})
		processed, err := submitter.Inspect(context.Background(), actionID)
		if err != nil || processed.State != ProjectActionSubmitProcessed || !processed.Processed || processed.RunID != "run-fake-1" {
			t.Fatalf("processed Inspect = %+v err=%v, want processed run-fake-1", processed, err)
		}
		replay, err = submitter.Submit(context.Background(), req, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil || replay.State != ProjectActionSubmitProcessed || !replay.Processed || replay.RunID != "run-fake-1" || replay.ResubmitSuggested {
			t.Fatalf("processed replay = %+v err=%v, want processed run-fake-1", replay, err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("processed replay duplicated execution: calls=%d", executor.executeCount())
		}
		lcClaimRequireNoLocks(t)
	})

	t.Run("same action id with different graph or target is rejected", func(t *testing.T) {
		store := lcOpenGapStore(t, t.TempDir())
		executor := newLCSubmitFakeExecutor()
		submitter := NewProjectActionSubmitter(store, executor)
		base := lcSubmitRequest("dec-dup", 2, "task-one", "graph-one")
		baseRes, err := submitter.Submit(context.Background(), base, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
		if err != nil || !baseRes.Started {
			t.Fatalf("base submit = %+v err=%v, want started", baseRes, err)
		}
		same := base
		if DeriveProjectActionSubmitID(same) != baseRes.ActionID {
			t.Fatalf("derived action id changed for identical request")
		}
		otherSeq := base
		otherSeq.ActionSeq = 3
		otherContext := base
		otherContext.ContextKey = "context-other"
		if DeriveProjectActionSubmitID(otherSeq) == baseRes.ActionID || DeriveProjectActionSubmitID(otherContext) == baseRes.ActionID {
			t.Fatalf("action id did not derive from decision identity and action seq")
		}
		changedGraph := base
		changedGraph.GraphDigest = "graph-two"
		if DeriveProjectActionSubmitID(changedGraph) != baseRes.ActionID {
			t.Fatalf("different graph must reuse the derived action id to conflict")
		}
		if _, err := submitter.Submit(context.Background(), changedGraph, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()}); !errors.Is(err, ErrProjectActionSubmitConflict) || !errors.Is(err, ErrProjectRecoveryConflict) {
			t.Fatalf("different graph err = %v, want conflict", err)
		}
		changedTarget := base
		changedTarget.TaskID = "task-two"
		if _, err := submitter.Submit(context.Background(), changedTarget, ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()}); !errors.Is(err, ErrProjectActionSubmitConflict) {
			t.Fatalf("different target err = %v, want conflict", err)
		}
		if executor.executeCount() != 1 {
			t.Fatalf("conflicting request caused side effect: calls=%d", executor.executeCount())
		}
		stored, err := store.ProjectRecovery().GetResponsibility(context.Background(), baseRes.ActionID)
		if err != nil || stored.TaskID != "task-one" || stored.ActionNo != 2 {
			t.Fatalf("stored original = %+v err=%v, want task-one action_no=2", stored, err)
		}
		lcClaimRequireNoLocks(t)
	})
}
