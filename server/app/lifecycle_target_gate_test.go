package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/mindfs"
)

type lifecycleGateLauncher struct {
	mu       sync.Mutex
	launches int
	stops    int
}

func (l *lifecycleGateLauncher) Launch(_ context.Context, actionID string, _ actionclass.GrantRequest) (actionclass.LaunchResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launches++
	return actionclass.LaunchResult{ProcessID: "proc-" + actionID, Started: true}, nil
}

func (l *lifecycleGateLauncher) Stop(context.Context, string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stops++
	return true, nil
}

func (l *lifecycleGateLauncher) Probe(context.Context, string) (actionclass.ProcessState, error) {
	return actionclass.ProcessRunning, nil
}

func (l *lifecycleGateLauncher) LaunchCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.launches
}

type lifecycleGateFixture struct {
	*lifecycleAuthorityFixture
	engine   *actionclass.GrantEngine
	launcher *lifecycleGateLauncher
	gate     *actionclass.TargetGate
	conn     actionclass.TargetConnection
}

func newLifecycleGateFixture(t *testing.T) *lifecycleGateFixture {
	t.Helper()
	f := newLifecycleAuthorityFixture(t)
	f.grantMandate(1, 1, []string{"manage"}, time.Now().UTC().Add(time.Hour))
	engine, err := actionclass.NewGrantEngineAt(t.TempDir())
	if err != nil {
		t.Fatalf("grant engine: %v", err)
	}
	launcher := &lifecycleGateLauncher{}
	gate := actionclass.NewTargetGate(engine, launcher)
	rechecker := newLifecycleTargetRecheck(f.projects, f.owners, f.svc, f.link)
	gate.SetRecheck(rechecker.Recheck)
	return &lifecycleGateFixture{
		lifecycleAuthorityFixture: f,
		engine:                    engine,
		launcher:                  launcher,
		gate:                      gate,
		conn: actionclass.TargetConnection{
			ID: "conn-1", Instance: "inst-home", TargetNode: "home", Connected: true,
		},
	}
}

func (f *lifecycleGateFixture) request(actionID string) actionclass.GrantRequest {
	return actionclass.GrantRequest{
		ActionID: actionID, TaskID: f.taskB, ProjectID: f.refB.ProjectID,
		TargetNode: f.refB.NodeID, RootID: f.refB.RootID, RootInstance: f.refB.RootInstance,
		Revision: f.refB.Revision, Action: "task.run",
		Resource: "resource-" + actionID, ParamsDigest: "digest-1",
		ConnectionID: f.conn.ID, ExecutionInstance: f.conn.Instance,
		MandateGeneration: 1, DecisionVersion: 1,
		ActorID: "acct-1", ActorRole: string(actionclass.RoleChat), SessionKey: "sess-chat",
		Scopes: []string{"manage"},
	}
}

func (f *lifecycleGateFixture) recordAction(actionID string) {
	f.t.Helper()
	if err := f.ownB.RecordAuthorizedAction(f.ctx, f.refB, mindfs.ProjectAuthorizedAction{
		ActionID: actionID, Scope: "manage",
	}); err != nil {
		f.t.Fatalf("record authorized action %s: %v", actionID, err)
	}
}

func (f *lifecycleGateFixture) grant(req actionclass.GrantRequest) actionclass.ExecutionPermit {
	f.t.Helper()
	if _, err := f.engine.Prepare(f.ctx, req); err != nil {
		f.t.Fatalf("prepare: %v", err)
	}
	permit, err := f.engine.CommitGrant(f.ctx, req.ActionID, actionclass.GrantDecision{
		DecisionVersion: req.DecisionVersion, MandateGeneration: req.MandateGeneration,
		MandateValid: true, TargetNode: req.TargetNode,
		ExecutionInstance: req.ExecutionInstance, ConnectionID: req.ConnectionID,
	})
	if err != nil {
		f.t.Fatalf("commit: %v", err)
	}
	return permit
}

// 取消先到 → 实际启动零次；许可先到 → 进入在途，停止只回执不重复启动。
func TestLCTargetGateCancelFirstAndGrantFirst(t *testing.T) {
	f := newLifecycleGateFixture(t)
	f.recordAction("act-cancel")
	req := f.request("act-cancel")
	if _, err := f.engine.Prepare(f.ctx, req); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	rec, err := f.engine.Cancel(f.ctx, req.TaskID, req.ActionID, "cancel first")
	if err != nil || rec.State != actionclass.GrantCancelled {
		t.Fatalf("cancel state=%s err=%v", rec.State, err)
	}
	permit, err := f.engine.CommitGrant(f.ctx, req.ActionID, actionclass.GrantDecision{
		DecisionVersion: 1, MandateGeneration: 1, MandateValid: true,
		TargetNode: req.TargetNode, ExecutionInstance: req.ExecutionInstance, ConnectionID: req.ConnectionID,
	})
	if !errors.Is(err, actionclass.ErrGrantCancelled) {
		t.Fatalf("commit after cancel err=%v, want ErrGrantCancelled", err)
	}
	if _, err := f.gate.Start(f.ctx, f.conn, permit); err == nil {
		t.Fatal("start after cancel unexpectedly succeeded")
	}
	if f.launcher.LaunchCount() != 0 {
		t.Fatalf("launch count after cancel-first = %d, want 0", f.launcher.LaunchCount())
	}

	f2 := newLifecycleGateFixture(t)
	f2.recordAction("act-first")
	req2 := f2.request("act-first")
	permit2 := f2.grant(req2)
	if _, err := f2.gate.Start(f2.ctx, f2.conn, permit2); err != nil {
		t.Fatalf("start grant-first: %v", err)
	}
	if f2.launcher.LaunchCount() != 1 {
		t.Fatalf("launch count = %d, want 1", f2.launcher.LaunchCount())
	}
	rec2, _ := f2.engine.Record(req2.ActionID)
	if rec2.State != actionclass.GrantInFlight || rec2.LaunchCount != 1 {
		t.Fatalf("after start state=%s launch_count=%d", rec2.State, rec2.LaunchCount)
	}
	if _, err := f2.gate.Start(f2.ctx, f2.conn, permit2); err == nil {
		t.Fatal("replayed start unexpectedly succeeded")
	}
	if f2.launcher.LaunchCount() != 1 {
		t.Fatalf("launch count after replay = %d, want 1", f2.launcher.LaunchCount())
	}
	if _, err := f2.engine.Cancel(f2.ctx, req2.TaskID, req2.ActionID, "stop in flight"); err != nil {
		t.Fatalf("cancel in flight: %v", err)
	}
	rec2, _ = f2.engine.Record(req2.ActionID)
	if rec2.State != actionclass.GrantInFlight || !rec2.StopRequested {
		t.Fatalf("in-flight cancel state=%s stop=%v", rec2.State, rec2.StopRequested)
	}
	receipt, err := f2.gate.Stop(f2.ctx, req2.ActionID, "stop in flight")
	if err != nil || !receipt.Confirmed {
		t.Fatalf("stop receipt=%+v err=%v", receipt, err)
	}
	if f2.launcher.LaunchCount() != 1 {
		t.Fatalf("launch count after stop = %d, want 1", f2.launcher.LaunchCount())
	}
}

// 目标端复核：缺动作授权、版本推进、委托撤销/代次/作用域、确认停止、断线都拒绝启动。
func TestLCTargetGateRequiresRecordedScope(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded string
		scopes   []string
	}{
		{"recorded_read_only", "read", []string{"manage"}},
		{"missing_scope", "manage", nil},
		{"empty_scope", "manage", []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLifecycleGateFixture(t)
			req := f.request("act-scope")
			req.Scopes = tc.scopes
			if err := f.ownB.RecordAuthorizedAction(f.ctx, f.refB, mindfs.ProjectAuthorizedAction{
				ActionID: req.ActionID, Scope: tc.recorded,
			}); err != nil {
				t.Fatal(err)
			}
			permit := f.grant(req)
			if _, err := f.gate.Start(f.ctx, f.conn, permit); err == nil || f.launcher.LaunchCount() != 0 {
				t.Fatalf("expected refusal before launch, err=%v launches=%d", err, f.launcher.LaunchCount())
			}
		})
	}
}

func TestLCTargetGateRecheckRefusesInvalidState(t *testing.T) {
	t.Run("missing_authorized_action_then_record_allows", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		req := f.request("act-missing")
		permit := f.grant(req)
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantRecheck) {
			t.Fatalf("start missing action err=%v, want ErrGrantRecheck", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
		f.recordAction("act-missing")
		if _, err := f.gate.Start(f.ctx, f.conn, permit); err != nil {
			t.Fatalf("start after authorization record: %v", err)
		}
		if f.launcher.LaunchCount() != 1 {
			t.Fatalf("launch count = %d, want 1", f.launcher.LaunchCount())
		}
	})
	t.Run("decision_version_advanced", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		permit := f.grant(req)
		if _, err := f.ownB.WriteProjectDecision(f.ctx, f.refB, mindfs.ProjectDecisionWrite{
			RequestID: "dec-req-2", DecisionID: "dec-2", ExpectedVersion: 1,
			Kind: "project_policy", PayloadJSON: `{"version":2}`,
		}); err != nil {
			t.Fatalf("advance decision: %v", err)
		}
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantStaleVersion) {
			t.Fatalf("start stale decision err=%v, want ErrGrantStaleVersion", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
	})
	t.Run("mandate_revoked", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		permit := f.grant(req)
		if _, err := f.owners.RevokeWorkMandate(req.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat"); err != nil {
			t.Fatalf("revoke mandate: %v", err)
		}
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantMandate) {
			t.Fatalf("start revoked mandate err=%v, want ErrGrantMandate", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
	})
	t.Run("mandate_generation_or_scope_stale", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		req.MandateGeneration = 2
		permit := f.grant(req)
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantStaleVersion) {
			t.Fatalf("start stale generation err=%v, want ErrGrantStaleVersion", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}

		f2 := newLifecycleGateFixture(t)
		f2.recordAction("act-main")
		req2 := f2.request("act-main")
		req2.Scopes = []string{"delete"}
		permit2 := f2.grant(req2)
		if _, err := f2.gate.Start(f2.ctx, f2.conn, permit2); !errors.Is(err, actionclass.ErrGrantMandate) {
			t.Fatalf("start out-of-scope err=%v, want ErrGrantMandate", err)
		}
		if f2.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f2.launcher.LaunchCount())
		}
	})
	t.Run("confirmed_stop", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		permit := f.grant(req)
		if _, err := f.ownB.RequestProjectStop(f.ctx, f.refB, mindfs.ProjectStopRequest{
			RequestID: "stop-req-1", ActionID: "act-main", TargetNodeID: "home", TargetRootID: f.rootB.ID, Reachable: true,
		}); err != nil {
			t.Fatalf("request stop: %v", err)
		}
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantProhibited) {
			t.Fatalf("start stopped action err=%v, want ErrGrantProhibited", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
	})
	t.Run("offline_then_restored", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		permit := f.grant(req)
		f.link.available = false
		if _, err := f.gate.Start(f.ctx, f.conn, permit); !errors.Is(err, actionclass.ErrGrantRecheck) {
			t.Fatalf("start offline err=%v, want ErrGrantRecheck", err)
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
		f.link.available = true
		if _, err := f.gate.Start(f.ctx, f.conn, permit); err != nil {
			t.Fatalf("start after restore: %v", err)
		}
		if f.launcher.LaunchCount() != 1 {
			t.Fatalf("launch count = %d, want 1", f.launcher.LaunchCount())
		}
	})
	t.Run("disconnect_invalidates_permit", func(t *testing.T) {
		f := newLifecycleGateFixture(t)
		f.recordAction("act-main")
		req := f.request("act-main")
		permit := f.grant(req)
		if _, err := f.engine.Disconnect(f.ctx, f.conn.ID); err != nil {
			t.Fatalf("disconnect: %v", err)
		}
		if _, err := f.gate.Start(f.ctx, f.conn, permit); err == nil {
			t.Fatal("start after disconnect unexpectedly succeeded")
		}
		if f.launcher.LaunchCount() != 0 {
			t.Fatalf("launch count = %d, want 0", f.launcher.LaunchCount())
		}
	})
}

func TestLifecycleGrantRetiredRouterRejectedBeforePermitConsumed(t *testing.T) {
	f := newLifecycleGateFixture(t)
	rechecker := newLifecycleTargetRecheck(f.projects, f.owners, f.svc, f.link)
	f.gate.SetRecheck(lifecycleGrantLaunchRecheck(f.svc, rechecker.Recheck))
	f.recordAction("act-no-workflow")
	req := f.request("act-no-workflow")
	permit := f.grant(req)
	for i := 0; i < 2; i++ {
		result, err := f.gate.Start(f.ctx, f.conn, permit)
		if !errors.Is(err, mindfs.ErrProjectGrantUnsupported) || result.Started {
			t.Fatalf("start result=%+v err=%v", result, err)
		}
		rec, ok := f.engine.Record(req.ActionID)
		if !ok || rec.State != actionclass.GrantGranted || rec.LaunchAttempted || rec.LaunchCount != 0 || f.launcher.LaunchCount() != 0 {
			t.Fatalf("permit consumed: %+v", rec)
		}
	}
	if _, err := f.engine.Recover(f.ctx); err != nil {
		t.Fatal(err)
	}
	rec, ok := f.engine.Record(req.ActionID)
	if !ok || rec.State != actionclass.GrantCancelled || rec.LaunchAttempted {
		t.Fatalf("restart recovery = %+v", rec)
	}
	if _, err := f.gate.Start(f.ctx, f.conn, permit); err == nil || f.launcher.LaunchCount() != 0 {
		t.Fatalf("recovered permit launched: %v", err)
	}
}

func TestRetiredGrantRechecksExpiredMandateFirst(t *testing.T) {
	f := newLifecycleGateFixture(t)
	rechecker := newLifecycleTargetRecheck(f.projects, f.owners, f.svc, f.link)
	f.gate.SetRecheck(lifecycleGrantLaunchRecheck(f.svc, rechecker.Recheck))
	f.recordAction("act-expired-retired")
	req := f.request("act-expired-retired")
	permit := f.grant(req)
	f.grantMandate(2, 2, []string{"manage"}, time.Now().UTC().Add(-time.Minute))
	_, err := f.gate.Start(f.ctx, f.conn, permit)
	if err == nil || errors.Is(err, mindfs.ErrProjectGrantUnsupported) || f.launcher.LaunchCount() != 0 {
		t.Fatalf("expired grant err=%v", err)
	}
	rec, ok := f.engine.Record(req.ActionID)
	if !ok || rec.LaunchAttempted {
		t.Fatalf("expired grant changed: %+v", rec)
	}
}
