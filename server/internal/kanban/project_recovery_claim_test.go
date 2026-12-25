package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// lcClaimRuntime 是并发检查/执行测试用的共享假外部运行时：不自行去重，
// 每次 Write/Deliver/Act 调用都真实计数；阻塞在指定阶段的第一次调用上，
// 以便第二个同动作调用在第一次回调返回前重入。
type lcClaimRuntime struct {
	mu sync.Mutex

	written   bool
	delivered bool
	acted     bool

	writeCalls   int
	deliverCalls int
	actCalls     int

	blockStage string
	entered    chan struct{}
	secondHit  chan struct{}
	release    chan struct{}
	unblockOne sync.Once

	queryErrStage string
	queryErr      error
}

func newLCClaimRuntime(blockStage string) *lcClaimRuntime {
	return &lcClaimRuntime{
		blockStage: blockStage,
		entered:    make(chan struct{}, 1),
		secondHit:  make(chan struct{}, 1),
		release:    make(chan struct{}),
	}
}

func (r *lcClaimRuntime) unblock() {
	r.unblockOne.Do(func() { close(r.release) })
}

func (r *lcClaimRuntime) signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *lcClaimRuntime) enterStage(stage string, call int) {
	if r.blockStage != stage {
		return
	}
	if call == 1 {
		r.signal(r.entered)
		<-r.release
		return
	}
	r.signal(r.secondHit)
}

func (r *lcClaimRuntime) setSideEffects(written, delivered, acted bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.written, r.delivered, r.acted = written, delivered, acted
}

func (r *lcClaimRuntime) calls() (int, int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writeCalls, r.deliverCalls, r.actCalls
}

func (r *lcClaimRuntime) Write(ctx context.Context, _ ProjectResponsibilityRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.writeCalls++
	call := r.writeCalls
	r.mu.Unlock()
	r.enterStage("write", call)
	r.mu.Lock()
	r.written = true
	r.mu.Unlock()
	return nil
}

func (r *lcClaimRuntime) Written(ctx context.Context, _ ProjectResponsibilityRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.queryErrStage == "written" {
		return false, r.queryErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.written, nil
}

func (r *lcClaimRuntime) Deliver(ctx context.Context, _ ProjectResponsibilityRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.deliverCalls++
	call := r.deliverCalls
	r.mu.Unlock()
	r.enterStage("deliver", call)
	r.mu.Lock()
	r.delivered = true
	r.mu.Unlock()
	return nil
}

func (r *lcClaimRuntime) Delivered(ctx context.Context, _ ProjectResponsibilityRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.queryErrStage == "delivered" {
		return false, r.queryErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.delivered, nil
}

func (r *lcClaimRuntime) Act(ctx context.Context, _ ProjectResponsibilityRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.actCalls++
	call := r.actCalls
	r.mu.Unlock()
	r.enterStage("act", call)
	r.mu.Lock()
	r.acted = true
	r.mu.Unlock()
	return nil
}

func (r *lcClaimRuntime) Acted(ctx context.Context, _ ProjectResponsibilityRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.queryErrStage == "acted" {
		return false, r.queryErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.acted, nil
}

type lcClaimResult struct {
	rec ProjectResponsibilityRecord
	err error
}

func lcClaimRecord(actionID, body string) ProjectResponsibilityRecord {
	return ProjectResponsibilityRecord{
		ActionID: actionID, ActionNo: 21, RootID: "root-gap", ProjectID: "proj-gap",
		SessionKey: "session-gap", TaskID: "task-gap", RunID: "run-claim",
		Body: body, PayloadJSON: `{"kind":"claim-concurrency"}`,
		DueAt: time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC),
	}
}

func lcClaimLockCount() int {
	projectRecoveryClaims.mu.Lock()
	defer projectRecoveryClaims.mu.Unlock()
	return len(projectRecoveryClaims.locks)
}

func lcClaimRequireNoLocks(t *testing.T) {
	t.Helper()
	if n := lcClaimLockCount(); n != 0 {
		t.Fatalf("project recovery claim locks leaked: %d entries remain", n)
	}
}

// 第一处业务断言：同一个 TaskStore 的两个 ProjectRecovery() 句柄并发执行
// 相同 ActionID，在第一次回调返回前重入时，真实副作用调用仍必须各只有一次。
// 修复前基线会在 Write/Deliver/Act 阶段出现重复调用。
func TestLCResponsibilityConcurrent(t *testing.T) {
	t.Run("same action reentry before first stage returns runs each side effect once", func(t *testing.T) {
		for _, stage := range []string{"write", "deliver", "act"} {
			t.Run(stage, func(t *testing.T) { lcClaimConcurrentStage(t, stage) })
		}
	})
	t.Run("different actions still run in parallel", lcClaimDifferentActionsParallel)
	t.Run("waiting on same action is cancellable", lcClaimWaitingCancellation)
	t.Run("same action id with changed payload still conflicts", lcClaimChangedPayloadConflict)
	t.Run("state query errors are not treated as missing side effects", lcClaimQueryErrors)
}

func lcClaimConcurrentStage(t *testing.T, stage string) {
	t.Helper()
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir())
	rt := newLCClaimRuntime(stage)
	defer rt.unblock()
	rec := lcClaimRecord("act-concurrent-"+stage, "concurrent body")

	firstCh := make(chan lcClaimResult, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		out, err := store.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "first"})
		firstCh <- lcClaimResult{rec: out, err: err}
	}()
	defer func() {
		rt.unblock()
		wg.Wait()
	}()
	select {
	case <-rt.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first RunResponsibility never reached blocked stage")
	}

	started := make(chan struct{})
	secondCh := make(chan lcClaimResult, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(started)
		out, err := store.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "second"})
		secondCh <- lcClaimResult{rec: out, err: err}
	}()
	<-started
	select {
	case <-rt.secondHit:
	case <-time.After(time.Second):
	}

	// 第一次回调尚未返回；同号第二次调用不得进入真实副作用。
	// 屏障位于当前阶段：此前阶段已完成，之后的阶段尚未开始。
	wantWrite, wantDeliver, wantAct := 1, 0, 0
	switch stage {
	case "deliver":
		wantDeliver = 1
	case "act":
		wantDeliver, wantAct = 1, 1
	}
	writeCalls, deliverCalls, actCalls := rt.calls()
	if writeCalls != wantWrite || deliverCalls != wantDeliver || actCalls != wantAct {
		t.Fatalf("concurrent same-action calls write=%d deliver=%d act=%d, want %d/%d/%d while first %s callback is blocked",
			writeCalls, deliverCalls, actCalls, wantWrite, wantDeliver, wantAct, stage)
	}

	rt.unblock()
	wg.Wait()
	first := <-firstCh
	second := <-secondCh
	if first.err != nil || second.err != nil {
		t.Fatalf("RunResponsibility errors first=%v second=%v", first.err, second.err)
	}
	for name, got := range map[string]ProjectResponsibilityRecord{"first": first.rec, "second": second.rec} {
		if got.ActionID != rec.ActionID || got.ActionNo != rec.ActionNo || got.State != ProjectResponsibilityCompleted {
			t.Fatalf("%s result = %+v, want completed original action id/no", name, got)
		}
	}
	writeCalls, deliverCalls, actCalls = rt.calls()
	if writeCalls != 1 || deliverCalls != 1 || actCalls != 1 {
		t.Fatalf("final calls write=%d deliver=%d act=%d, want 1/1/1", writeCalls, deliverCalls, actCalls)
	}
	lcClaimRequireNoLocks(t)
}

func lcClaimDifferentActionsParallel(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir())
	rtA := newLCClaimRuntime("act")
	defer rtA.unblock()
	rtB := newLCClaimRuntime("")
	recA := lcClaimRecord("act-parallel-a", "action a")
	recB := lcClaimRecord("act-parallel-b", "action b")
	recB.ActionNo = 22

	firstDone := make(chan lcClaimResult, 1)
	go func() {
		out, err := store.ProjectRecovery().RunResponsibility(ctx, recA, rtA, ProjectRecoveryOptions{Claimer: "a"})
		firstDone <- lcClaimResult{rec: out, err: err}
	}()
	var firstOnce sync.Once
	var firstRes lcClaimResult
	waitFirst := func() lcClaimResult {
		firstOnce.Do(func() { firstRes = <-firstDone })
		return firstRes
	}
	defer func() {
		rtA.unblock()
		waitFirst()
	}()
	select {
	case <-rtA.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("action A never reached blocked Act")
	}

	secondDone := make(chan lcClaimResult, 1)
	go func() {
		out, err := store.ProjectRecovery().RunResponsibility(ctx, recB, rtB, ProjectRecoveryOptions{Claimer: "b"})
		secondDone <- lcClaimResult{rec: out, err: err}
	}()
	select {
	case out := <-secondDone:
		if out.err != nil || out.rec.State != ProjectResponsibilityCompleted || out.rec.ActionID != recB.ActionID {
			t.Fatalf("different action result = %+v err=%v", out.rec, out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("different action blocked behind in-flight same-DB action")
	}
	rtA.unblock()
	if out := waitFirst(); out.err != nil || out.rec.State != ProjectResponsibilityCompleted {
		t.Fatalf("action A result = %+v err=%v", out.rec, out.err)
	}
	if w, d, a := rtA.calls(); w != 1 || d != 1 || a != 1 {
		t.Fatalf("action A calls write=%d deliver=%d act=%d, want 1/1/1", w, d, a)
	}
	if w, d, a := rtB.calls(); w != 1 || d != 1 || a != 1 {
		t.Fatalf("action B calls write=%d deliver=%d act=%d, want 1/1/1", w, d, a)
	}
	lcClaimRequireNoLocks(t)
}

func lcClaimWaitingCancellation(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir())
	rt := newLCClaimRuntime("act")
	defer rt.unblock()
	rec := lcClaimRecord("act-cancel-waiter", "cancel body")

	firstDone := make(chan lcClaimResult, 1)
	go func() {
		out, err := store.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "holder"})
		firstDone <- lcClaimResult{rec: out, err: err}
	}()
	var firstOnce sync.Once
	var firstRes lcClaimResult
	waitFirst := func() lcClaimResult {
		firstOnce.Do(func() { firstRes = <-firstDone })
		return firstRes
	}
	defer func() {
		rt.unblock()
		waitFirst()
	}()
	select {
	case <-rt.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("holder never reached blocked Act")
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	waiterDone := make(chan lcClaimResult, 1)
	go func() {
		close(started)
		out, err := store.ProjectRecovery().RunResponsibility(waitCtx, rec, rt, ProjectRecoveryOptions{Claimer: "waiter"})
		waiterDone <- lcClaimResult{rec: out, err: err}
	}()
	<-started
	cancel()
	select {
	case out := <-waiterDone:
		if !errors.Is(out.err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v, want context.Canceled", out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled waiter did not return while holder callback was blocked")
	}
	if w, d, a := rt.calls(); w != 1 || d != 1 || a != 1 {
		t.Fatalf("after canceled waiter calls write=%d deliver=%d act=%d, want 1/1/1", w, d, a)
	}
	if n := lcClaimLockCount(); n != 1 {
		t.Fatalf("claim locks after canceled waiter = %d, want 1 (holder only)", n)
	}
	rt.unblock()
	if out := waitFirst(); out.err != nil || out.rec.State != ProjectResponsibilityCompleted {
		t.Fatalf("holder result = %+v err=%v", out.rec, out.err)
	}
	if w, d, a := rt.calls(); w != 1 || d != 1 || a != 1 {
		t.Fatalf("final calls write=%d deliver=%d act=%d, want 1/1/1", w, d, a)
	}
	lcClaimRequireNoLocks(t)
}

func lcClaimChangedPayloadConflict(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir())
	rt := newLCClaimRuntime("")
	rec := lcClaimRecord("act-conflict", "original body")
	if out, err := store.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "first"}); err != nil || out.State != ProjectResponsibilityCompleted {
		t.Fatalf("first run = %+v err=%v", out, err)
	}
	for _, mutate := range []func(*ProjectResponsibilityRecord){
		func(r *ProjectResponsibilityRecord) { r.Body = "changed body" },
		func(r *ProjectResponsibilityRecord) { r.PayloadJSON = `{"kind":"different"}` },
		func(r *ProjectResponsibilityRecord) { r.ProjectID = "proj-other" },
	} {
		changed := rec
		mutate(&changed)
		if _, err := store.ProjectRecovery().RunResponsibility(ctx, changed, rt, ProjectRecoveryOptions{}); !errors.Is(err, ErrProjectRecoveryConflict) {
			t.Fatalf("changed payload accepted: err=%v, want ErrProjectRecoveryConflict", err)
		}
	}
	if w, d, a := rt.calls(); w != 1 || d != 1 || a != 1 {
		t.Fatalf("conflict runs repeated side effects write=%d deliver=%d act=%d, want 1/1/1", w, d, a)
	}
	lcClaimRequireNoLocks(t)
}

func lcClaimQueryErrors(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		stage string
		setup func(*lcClaimRuntime)
	}{
		{"written", func(r *lcClaimRuntime) { r.setSideEffects(false, false, false) }},
		{"delivered", func(r *lcClaimRuntime) { r.setSideEffects(true, false, false) }},
		{"acted", func(r *lcClaimRuntime) { r.setSideEffects(true, true, false) }},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			store := lcOpenGapStore(t, t.TempDir())
			queryErr := errors.New("state query failed")
			rt := newLCClaimRuntime("")
			rt.queryErrStage = tc.stage
			rt.queryErr = queryErr
			tc.setup(rt)
			rec := lcClaimRecord("act-query-"+tc.stage, "query error body")
			if _, err := store.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{}); !errors.Is(err, queryErr) {
				t.Fatalf("err = %v, want wrapped %v", err, queryErr)
			}
			if w, d, a := rt.calls(); w != 0 || d != 0 || a != 0 {
				t.Fatalf("query error %s still executed side effects write=%d deliver=%d act=%d", tc.stage, w, d, a)
			}
			stored, err := store.ProjectRecovery().GetResponsibility(ctx, rec.ActionID)
			if err != nil || stored.State == ProjectResponsibilityCompleted {
				t.Fatalf("stored after %s query error = %+v err=%v, want pending", tc.stage, stored, err)
			}
			lcClaimRequireNoLocks(t)
		})
	}
}
