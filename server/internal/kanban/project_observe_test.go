package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 4b 外部观察源测试替身：显式声明只读授权，按用例注入观察结果或错误。
type lcObserveAdapter struct {
	authorized bool
	calls      int
	read       func(ctx context.Context, req ProjectObserveRequest) (ProjectObserveEvidence, error)
}

func (a *lcObserveAdapter) AuthorizedReadOnly() bool { return a.authorized }

func (a *lcObserveAdapter) ReadObservation(ctx context.Context, req ProjectObserveRequest) (ProjectObserveEvidence, error) {
	a.calls++
	if a.read != nil {
		return a.read(ctx, req)
	}
	return ProjectObserveEvidence{}, nil
}

func lcObserveRegistration(waitID, sourceID string) ProjectWaitRegistration {
	return ProjectWaitRegistration{
		WaitID: waitID, RootID: "root-gap", ProjectID: "proj-gap", SessionKey: "session-original",
		OwnerRef: "owner:project-router", RunID: "run-7", Mode: ProjectWaitModeAny,
		Target: lcWaitSetTarget("continue-after-verified-result"),
		Conditions: []ProjectWaitConditionSpec{{
			ConditionID: "cond-job", SourceKind: ProjectWaitSourceExternal,
			SourceID: sourceID, RunID: "run-7", Expect: "verified-done",
		}},
	}
}

func lcResponsibilityObserve(t *testing.T) {
	ctx := context.Background()
	clock := newLCWaitSetClock()
	now := clock.Now()
	store := lcOpenGapStore(t, t.TempDir()+"/db-observe")
	store.now = clock.Now

	disconnected := false
	cases := []struct {
		name       string
		ev         ProjectObserveEvidence
		signal     ProjectObserveSignal
		status     ProjectWaitObservationStatus
		reasonPart string
	}{
		{
			name: "heartbeat expired is not success",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Kind: ProjectObserveHeartbeat,
				HeartbeatAt: now.Add(-2 * time.Minute), HeartbeatTTL: time.Minute,
			},
			signal: ProjectObserveSignalHeartbeatExpired, status: ProjectWaitObservationPending,
			reasonPart: "heartbeat",
		},
		{
			name: "observer disconnected is not success",
			ev: ProjectObserveEvidence{
				RunID: "run-7", ObserverConnected: &disconnected,
			},
			signal: ProjectObserveSignalObserverDisconnected, status: ProjectWaitObservationPending,
			reasonPart: "disconnected",
		},
		{
			name: "observer failure is not success",
			ev: ProjectObserveEvidence{
				RunID: "run-7", ObserverError: "adapter backend down",
			},
			signal: ProjectObserveSignalObserverFailure, status: ProjectWaitObservationPending,
			reasonPart: "adapter backend down",
		},
		{
			name: "checkpoint is progress only",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Kind: ProjectObserveCheckpoint, Checkpoint: "step-2",
				PID: 4242, OutputPath: "progress.log", OutputBytes: 128,
			},
			signal: ProjectObserveSignalCheckpoint, status: ProjectWaitObservationPending,
			reasonPart: "checkpoint",
		},
		{
			name: "run change is not explicit failure",
			ev: ProjectObserveEvidence{
				RunID: "run-7", ObservedRunID: "run-8", Kind: ProjectObserveExplicitSuccess,
				Authoritative: true, ChangeVersion: "run-8",
			},
			signal: ProjectObserveSignalRunChanged, status: ProjectWaitObservationException,
			reasonPart: "run",
		},
		{
			name: "explicit failure",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Kind: ProjectObserveExplicitFailure,
				Authoritative: true, Detail: "process exited 1",
			},
			signal: ProjectObserveSignalExplicitFailure, status: ProjectWaitObservationException,
			reasonPart: "process exited 1",
		},
		{
			name: "pid and nonempty output alone cannot succeed",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Kind: ProjectObserveExplicitSuccess,
				Authoritative: false, PID: 4242, OutputPath: "result.txt", OutputBytes: 12,
			},
			signal: ProjectObserveSignalPending, status: ProjectWaitObservationPending,
			reasonPart: "authoritative",
		},
		{
			name: "empty output file cannot succeed",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Authoritative: true, OutputPath: "result.txt", OutputBytes: 0,
			},
			signal: ProjectObserveSignalPending, status: ProjectWaitObservationPending,
			reasonPart: "output",
		},
		{
			name: "authoritative explicit success",
			ev: ProjectObserveEvidence{
				RunID: "run-7", Kind: ProjectObserveExplicitSuccess,
				Authoritative: true, ChangeVersion: "done-v1", Detail: "verified result",
			},
			signal: ProjectObserveSignalSucceeded, status: ProjectWaitObservationSatisfied,
			reasonPart: "verified result",
		},
	}
	for _, tc := range cases {
		tc.ev.SourceKind = ProjectWaitSourceExternal
		tc.ev.SourceID = "job-classify"
		class, err := ClassifyProjectObservation(tc.ev, now)
		if err != nil {
			t.Fatalf("%s: ClassifyProjectObservation: %v", tc.name, err)
		}
		if class.Signal != tc.signal || class.Status != tc.status {
			t.Fatalf("%s: class=%+v, want signal=%s status=%s", tc.name, class, tc.signal, tc.status)
		}
		if tc.reasonPart != "" && !containsFold(class.Reason, tc.reasonPart) {
			t.Fatalf("%s: reason=%q missing %q", tc.name, class.Reason, tc.reasonPart)
		}
	}

	// 授权只读外部适配器：失败后退避，退避期内不触达适配器；到期核实成功后结算。
	ws := store.WaitSet()
	if _, created, err := ws.RegisterWait(ctx, lcObserveRegistration("wait-observe", "job-backoff")); err != nil || !created {
		t.Fatalf("RegisterWait observe = created=%v err=%v", created, err)
	}
	observe := store.ProjectObserve()
	observe.SetBackoff(30*time.Second, 10*time.Minute)
	boom := errors.New("external reader unavailable")
	adapter := &lcObserveAdapter{authorized: true}
	adapter.read = func(context.Context, ProjectObserveRequest) (ProjectObserveEvidence, error) {
		return ProjectObserveEvidence{}, boom
	}
	req := ProjectObserveRequest{
		RootID: "root-gap", ProjectID: "proj-gap", TaskID: "task-gap",
		RunID: "run-7", SourceID: "job-backoff",
	}
	res, err := observe.ObserveExternal(ctx, ws, "wait-observe", "cond-job", req, adapter)
	if !errors.Is(err, boom) || res.Skipped || res.Class.Signal != ProjectObserveSignalObserverFailure {
		t.Fatalf("first ObserveExternal res=%+v err=%v, want observer failure and injected error", res, err)
	}
	if adapter.calls != 1 {
		t.Fatalf("adapter calls = %d, want 1", adapter.calls)
	}
	next, err := observe.NextCheck(ctx, "root-gap", ProjectWaitSourceExternal, "job-backoff")
	if err != nil || !next.Equal(now.Add(30*time.Second)) {
		t.Fatalf("NextCheck = %s err=%v, want %s", next, err, now.Add(30*time.Second))
	}
	res, err = observe.ObserveExternal(ctx, ws, "wait-observe", "cond-job", req, adapter)
	if err != nil || !res.Skipped || adapter.calls != 1 {
		t.Fatalf("backoff call res=%+v calls=%d err=%v, want skipped with no adapter call", res, adapter.calls, err)
	}
	clock.Advance(31 * time.Second)
	adapter.read = func(context.Context, ProjectObserveRequest) (ProjectObserveEvidence, error) {
		return ProjectObserveEvidence{
			SourceKind: ProjectWaitSourceExternal, SourceID: "job-backoff", RunID: "run-7",
			ChangeVersion: "verified-v1", Kind: ProjectObserveExplicitSuccess,
			Authoritative: true, Detail: "external result verified",
		}, nil
	}
	res, err = observe.ObserveExternal(ctx, ws, "wait-observe", "cond-job", req, adapter)
	if err != nil || res.Skipped || !res.Applied || res.Wait.Status != ProjectWaitStatusSatisfied {
		t.Fatalf("due ObserveExternal res=%+v err=%v, want applied satisfied", res, err)
	}
	if adapter.calls != 2 {
		t.Fatalf("adapter calls after backoff = %d, want 2", adapter.calls)
	}

	// 未授权适配器不得被调用。
	if _, created, err := ws.RegisterWait(ctx, lcObserveRegistration("wait-unauthorized", "job-unauth")); err != nil || !created {
		t.Fatalf("RegisterWait unauthorized = created=%v err=%v", created, err)
	}
	unauth := &lcObserveAdapter{authorized: false}
	req.SourceID = "job-unauth"
	res, err = observe.ObserveExternal(ctx, ws, "wait-unauthorized", "cond-job", req, unauth)
	if !errors.Is(err, ErrProjectObserveUnauthorized) || unauth.calls != 0 {
		t.Fatalf("unauthorized adapter res=%+v calls=%d err=%v, want refusal with zero calls", res, unauth.calls, err)
	}

	// 本地事件：检查点/心跳过期不结算，明确成功才结算；PID/空文件不判成功。
	if _, created, err := ws.RegisterWait(ctx, lcObserveRegistration("wait-local", "job-local")); err != nil || !created {
		t.Fatalf("RegisterWait local = created=%v err=%v", created, err)
	}
	local := ProjectObserveEvidence{
		SourceKind: ProjectWaitSourceExternal, SourceID: "job-local", RunID: "run-7",
		ChangeVersion: "cp-1", Kind: ProjectObserveCheckpoint, Checkpoint: "step-1", PID: 77,
	}
	res, err = observe.ObserveLocalEvent(ctx, ws, "wait-local", "cond-job", local)
	if err != nil || res.Wait.Status != ProjectWaitStatusWaiting || res.Class.Signal != ProjectObserveSignalCheckpoint {
		t.Fatalf("local checkpoint res=%+v err=%v, want waiting checkpoint", res, err)
	}
	local.ChangeVersion = "done-local"
	local.Kind = ProjectObserveExplicitSuccess
	local.Authoritative = false
	local.PID = 77
	local.OutputBytes = 0
	res, err = observe.ObserveLocalEvent(ctx, ws, "wait-local", "cond-job", local)
	if err != nil || res.Wait.Status != ProjectWaitStatusWaiting || res.Class.Signal != ProjectObserveSignalPending {
		t.Fatalf("local unverified success res=%+v err=%v, want still waiting", res, err)
	}
	local.ChangeVersion = "done-local-verified"
	local.Authoritative = true
	res, err = observe.ObserveLocalEvent(ctx, ws, "wait-local", "cond-job", local)
	if err != nil || res.Wait.Status != ProjectWaitStatusSatisfied || res.Class.Signal != ProjectObserveSignalSucceeded {
		t.Fatalf("local verified success res=%+v err=%v, want satisfied", res, err)
	}
}

func containsFold(text, part string) bool {
	return len(part) == 0 || (len(text) >= len(part) && indexFold(text, part) >= 0)
}

func indexFold(text, part string) int {
	for i := 0; i+len(part) <= len(text); i++ {
		match := true
		for j := 0; j < len(part); j++ {
			a, b := text[i+j], part[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
