package actionclass

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestLCGrantRace(t *testing.T) {
	ctx := context.Background()

	t.Run("取消先到零启动并释放资源", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		req := grantRequest("act-cancel-first", "task-1", "workspace-1", "conn-1", "exec-1")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)

		rec, err := engine.Cancel(ctx, "task-1", req.ActionID, "user stopped before start")
		if err != nil {
			t.Fatal(err)
		}
		if rec.State != GrantCancelled || rec.StopReceipt == nil || !rec.StopReceipt.Confirmed {
			t.Fatalf("cancel-first record = %+v", rec)
		}
		if _, err := gate.Start(ctx, grantConn(req), permit); !errors.Is(err, ErrGrantCancelled) {
			t.Fatalf("start after cancel err = %v; want ErrGrantCancelled", err)
		}
		if got := launcher.Launches(); got != 0 {
			t.Fatalf("actual launches = %d; want 0", got)
		}
		// 资源锁已释放，新任务可占用同一资源；同任务仍被停止标记阻断。
		next := grantRequest("act-after-cancel", "task-2", "workspace-1", "conn-1", "exec-1")
		mustPrepareGrant(t, engine, next)
		blocked := grantRequest("act-same-task", "task-1", "workspace-2", "conn-1", "exec-1")
		if _, err := engine.Prepare(ctx, blocked); !errors.Is(err, ErrGrantCancelled) {
			t.Fatalf("prepare stopped task err = %v; want ErrGrantCancelled", err)
		}
	})

	t.Run("prepare 后取消先到阻止授权提交", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		req := grantRequest("act-cancel-before-grant", "task-p", "workspace-p", "conn-p", "exec-p")
		mustPrepareGrant(t, engine, req)
		if _, err := engine.Cancel(ctx, "task-p", req.ActionID, "stop arrived first"); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.CommitGrant(ctx, req.ActionID, grantDecision(req)); !errors.Is(err, ErrGrantCancelled) {
			t.Fatalf("commit after cancel err = %v; want ErrGrantCancelled", err)
		}
		permit := ExecutionPermit{ActionID: req.ActionID, PermitID: "never-issued", Granted: true,
			ConnectionID: req.ConnectionID, ExecutionInstance: req.ExecutionInstance, TargetNode: req.TargetNode}
		_, _ = gate.Start(ctx, grantConn(req), permit)
		if got := launcher.Launches(); got != 0 {
			t.Fatalf("launches = %d; want 0", got)
		}
	})

	t.Run("许可先到进入在途且不能声称撤回", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		req := grantRequest("act-grant-first", "task-g", "workspace-g", "conn-g", "exec-g")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)
		res, err := gate.Start(ctx, grantConn(req), permit)
		if err != nil || !res.Started {
			t.Fatalf("start: res=%+v err=%v", res, err)
		}
		if got := launcher.Launches(); got != 1 {
			t.Fatalf("launches = %d; want 1", got)
		}
		rec, err := engine.Cancel(ctx, "task-g", req.ActionID, "too late")
		if err != nil {
			t.Fatal(err)
		}
		if rec.State != GrantInFlight || !rec.StopRequested || rec.StopReceipt != nil {
			t.Fatalf("cancel in-flight = %+v", rec)
		}
		if rec.Permit == nil || rec.Permit.Revoked {
			t.Fatalf("in-flight permit must not pretend retracted: %+v", rec.Permit)
		}
		receipt, err := gate.Stop(ctx, req.ActionID, "confirmed stop")
		if err != nil || !receipt.Confirmed {
			t.Fatalf("stop receipt=%+v err=%v", receipt, err)
		}
		rec, _ = engine.Record(req.ActionID)
		if rec.State != GrantStopped || rec.StopReceipt == nil {
			t.Fatalf("after stop = %+v", rec)
		}
		if _, err := gate.Start(ctx, grantConn(req), permit); err == nil {
			t.Fatal("reusing permit after stop must fail")
		}
		if got := launcher.Launches(); got != 1 {
			t.Fatalf("launches after replay = %d; want 1", got)
		}
	})

	t.Run("断线重放拒绝且不跨连接复用", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		req := grantRequest("act-disconnect", "task-d", "workspace-d", "conn-a", "exec-a")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)
		if _, err := gate.Start(ctx, grantConn(req), permit); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Disconnect(ctx, "conn-a"); err != nil {
			t.Fatal(err)
		}
		rec, _ := engine.Record(req.ActionID)
		if rec.State != GrantUnknown || rec.Permit == nil || !rec.Permit.Revoked {
			t.Fatalf("disconnected in-flight = %+v", rec)
		}
		replayConn := TargetConnection{ID: "conn-b", Instance: "exec-a", TargetNode: "nodeB", Connected: true}
		if _, err := gate.Start(ctx, replayConn, permit); err == nil {
			t.Fatal("replay on new connection must fail")
		}
		if _, err := gate.Start(ctx, grantConn(req), permit); err == nil {
			t.Fatal("replay with revoked permit must fail")
		}
		if got := launcher.Launches(); got != 1 {
			t.Fatalf("launches after replay = %d; want 1", got)
		}

		req2 := grantRequest("act-disconnect-early", "task-d2", "workspace-d2", "conn-e", "exec-e")
		mustPrepareGrant(t, engine, req2)
		permit2 := mustGrant(t, engine, req2)
		if _, err := engine.Disconnect(ctx, "conn-e"); err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Start(ctx, grantConn(req2), permit2); err == nil {
			t.Fatal("start after disconnect must fail")
		}
		if got := launcher.Launches(); got != 1 {
			t.Fatalf("early disconnect launches total = %d; want 1", got)
		}
	})

	t.Run("屏障后取消先到零启动", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		prepared := make(chan struct{})
		releasePrepare := make(chan struct{})
		engine.SetHooks(GrantHooks{AfterPrepare: func(string) error {
			close(prepared)
			<-releasePrepare
			return nil
		}})
		req := grantRequest("act-barrier-prepare", "task-bp", "workspace-bp", "conn-bp", "exec-bp")
		var prepareErr error
		var rec GrantRecord
		done := make(chan struct{})
		go func() {
			rec, prepareErr = engine.Prepare(ctx, req)
			close(done)
		}()
		<-prepared
		if _, err := engine.Cancel(ctx, "task-bp", req.ActionID, "cancel at prepare barrier"); err != nil {
			t.Fatal(err)
		}
		close(releasePrepare)
		<-done
		if prepareErr != nil {
			t.Fatal(prepareErr)
		}
		if rec.State != GrantCancelled {
			t.Fatalf("record at prepare barrier = %+v", rec)
		}
		if _, err := engine.CommitGrant(ctx, req.ActionID, grantDecision(req)); !errors.Is(err, ErrGrantCancelled) {
			t.Fatalf("commit err = %v; want ErrGrantCancelled", err)
		}
		if got := launcher.Launches(); got != 0 {
			t.Fatalf("launches = %d; want 0", got)
		}

		granted := make(chan struct{})
		releaseGrant := make(chan struct{})
		engine.SetHooks(GrantHooks{AfterGrant: func(string) error {
			close(granted)
			<-releaseGrant
			return nil
		}})
		req2 := grantRequest("act-barrier-grant", "task-bg", "workspace-bg", "conn-bg", "exec-bg")
		mustPrepareGrant(t, engine, req2)
		var permit ExecutionPermit
		var grantErr error
		grantDone := make(chan struct{})
		go func() {
			permit, grantErr = engine.CommitGrant(ctx, req2.ActionID, grantDecision(req2))
			close(grantDone)
		}()
		<-granted
		if _, err := engine.Cancel(ctx, "task-bg", req2.ActionID, "cancel at grant barrier"); err != nil {
			t.Fatal(err)
		}
		close(releaseGrant)
		<-grantDone
		if !errors.Is(grantErr, ErrGrantCancelled) || !permit.Revoked {
			t.Fatalf("grant at barrier permit=%+v err=%v", permit, grantErr)
		}
		if _, err := gate.Start(ctx, grantConn(req2), permit); err == nil {
			t.Fatal("start after grant-barrier cancel must fail")
		}
		if got := launcher.Launches(); got != 0 {
			t.Fatalf("launches after grant barrier = %d; want 0", got)
		}
	})

	t.Run("进程创建后屏障观察到在途", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		created := make(chan struct{})
		releaseCreate := make(chan struct{})
		engine.SetHooks(GrantHooks{AfterProcessCreate: func(string) error {
			close(created)
			<-releaseCreate
			return nil
		}})
		req := grantRequest("act-barrier-create", "task-bc", "workspace-bc", "conn-bc", "exec-bc")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)
		var startRes LaunchResult
		var startErr error
		done := make(chan struct{})
		go func() {
			startRes, startErr = gate.Start(ctx, grantConn(req), permit)
			close(done)
		}()
		<-created
		rec, err := engine.Cancel(ctx, "task-bc", req.ActionID, "cancel after process create")
		if err != nil {
			t.Fatal(err)
		}
		if rec.State != GrantInFlight || !rec.StopRequested || rec.StopReceipt != nil {
			t.Fatalf("cancel after create = %+v", rec)
		}
		close(releaseCreate)
		<-done
		if startErr != nil || !startRes.Started {
			t.Fatalf("start res=%+v err=%v", startRes, startErr)
		}
		if got := launcher.Launches(); got != 1 {
			t.Fatalf("launches = %d; want 1", got)
		}
		if _, err := gate.Stop(ctx, req.ActionID, "stop after create"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("进程创建后崩溃重启不二次启动", func(t *testing.T) {
		dir := t.TempDir()
		engine1, err := NewGrantEngineAt(dir)
		if err != nil {
			t.Fatal(err)
		}
		engine1.SetHooks(GrantHooks{AfterProcessCreate: func(string) error {
			return ErrGrantSimulatedCrash
		}})
		launcher1 := &fakeLauncher{}
		gate1 := NewTargetGate(engine1, launcher1)
		req := grantRequest("act-crash", "task-c", "workspace-c", "conn-c", "exec-c")
		mustPrepareGrant(t, engine1, req)
		permit := mustGrant(t, engine1, req)
		if _, err := gate1.Start(ctx, grantConn(req), permit); !errors.Is(err, ErrGrantSimulatedCrash) {
			t.Fatalf("start crash err = %v; want simulated crash", err)
		}
		if got := launcher1.Launches(); got != 1 {
			t.Fatalf("first process launches = %d; want 1", got)
		}

		engine2, err := NewGrantEngineAt(dir)
		if err != nil {
			t.Fatal(err)
		}
		recovered, err := engine2.Recover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(recovered) != 1 || recovered[0].State != GrantUnknown ||
			recovered[0].LaunchCount != 1 || !recovered[0].LaunchAttempted {
			t.Fatalf("recovered = %+v", recovered)
		}
		launcher2 := &fakeLauncher{probeState: ProcessRunning}
		gate2 := NewTargetGate(engine2, launcher2)
		if _, err := gate2.Start(ctx, grantConn(req), permit); err == nil {
			t.Fatal("restart replay must be rejected")
		}
		if got := launcher2.Launches(); got != 0 {
			t.Fatalf("second process launches = %d; want 0 (no relaunch)", got)
		}
		rec, _ := engine2.Record(req.ActionID)
		if rec.LaunchCount != 1 || rec.State != GrantUnknown {
			t.Fatalf("after replay record = %+v", rec)
		}
		receipt, err := gate2.Stop(ctx, req.ActionID, "reconcile after restart")
		if err != nil || !receipt.Confirmed {
			t.Fatalf("reconcile stop receipt=%+v err=%v", receipt, err)
		}
		if got := launcher2.Stops(); got != 1 {
			t.Fatalf("reconcile stops = %d; want 1", got)
		}
	})

	t.Run("目标端复核拒绝时零启动且1b缺权即拒", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		var rechecks atomic.Int32
		gate.SetRecheck(func(context.Context, GrantRecord) error {
			rechecks.Add(1)
			return ErrGrantRecheck
		})
		req := grantRequest("act-recheck", "task-r", "workspace-r", "conn-r", "exec-r")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)
		if _, err := gate.Start(ctx, grantConn(req), permit); !errors.Is(err, ErrGrantRecheck) {
			t.Fatalf("recheck err = %v", err)
		}
		if launcher.Launches() != 0 || rechecks.Load() != 1 {
			t.Fatalf("launches=%d rechecks=%d", launcher.Launches(), rechecks.Load())
		}

		env := newMatrixEnv(t)
		auth := NewAuthorizer(env.pm, nil)
		target := matrixTarget(env.refB, "nodeB", "rootB", "s2", "taskB")
		gate.SetRecheck(func(ctx context.Context, _ GrantRecord) error {
			dec := auth.Authorize(ctx, Request{
				Actor: matrixActor(RoleChat, "nodeA", "rootA", "s1", ""), Action: ActionTaskMessage, Target: target,
			})
			if !dec.Allowed {
				return errors.New(string(dec.Code))
			}
			return nil
		})
		req2 := grantRequest("act-ownership", "task-o", "workspace-o", "conn-o", "exec-o")
		mustPrepareGrant(t, engine, req2)
		permit2 := mustGrant(t, engine, req2)
		_, err = gate.Start(ctx, grantConn(req2), permit2)
		if err == nil || err.Error() != string(CodeOwnershipUnavailable) {
			t.Fatalf("target recheck err = %v; want %s", err, CodeOwnershipUnavailable)
		}
		if launcher.Launches() != 0 {
			t.Fatalf("launches after ownership deny = %d; want 0", launcher.Launches())
		}
	})

	t.Run("目标端检查不因超时放宽", func(t *testing.T) {
		engine, err := NewGrantEngineAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		launcher := &fakeLauncher{}
		gate := NewTargetGate(engine, launcher)
		req := grantRequest("act-slow-recheck", "task-s", "workspace-s", "conn-s", "exec-s")
		mustPrepareGrant(t, engine, req)
		permit := mustGrant(t, engine, req)
		gate.SetRecheck(func(ctx context.Context, _ GrantRecord) error {
			<-ctx.Done()
			return ctx.Err()
		})
		slowCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		if _, err := gate.Start(slowCtx, grantConn(req), permit); err == nil {
			t.Fatal("timed-out recheck must fail closed")
		}
		if launcher.Launches() != 0 {
			t.Fatalf("launches after timeout = %d; want 0", launcher.Launches())
		}
	})
}
