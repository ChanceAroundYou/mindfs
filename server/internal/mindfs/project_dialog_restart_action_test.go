package mindfs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A lost model response after a real launch is not proof that the user's input
// was answered. Before reconciliation the original launch and pending input must survive restart.
func TestProjectDialogRestartAfterLaunchEvidence(t *testing.T) {
	ctx := context.Background()
	var fx *lcDialogActionFixture
	var launched lcActionToolReply
	var launchErr error
	fx = newLCDialogActionFixture(t, "project_restart_action", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		launched, launchErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "restart-graph"))
		if launchErr != nil {
			return RouterAgentResult{}, launchErr
		}
		return RouterAgentResult{}, errors.New("response lost after launch")
	})
	fx.switchTaskToProject(t, "task-a")
	fx.registerPilot(t, "task-a", 2)
	msg := fx.postMessage(t, "restart-original", "启动工作并报告结果")
	fx.mustAuthorizeDialogAction(t, msg.ID, 0)
	binding := fx.mainBinding(t)
	life, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- fx.rs.ServeProjectDialog(life, binding) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected lost response")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dispatcher did not exit")
	}
	cancel()
	if launchErr != nil || launched.RunID == "" {
		t.Fatalf("launch %+v err=%v", launched, launchErr)
	}
	before := fx.mustActionState(t)
	if before.Runflows != 1 {
		t.Fatalf("state after launch: %+v", before)
	}
	fx.rs.Close()
	if err := fx.store.Close(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(fx.svc.Roots)
	svc.SetRouterConfig(fx.svc.RouterConfig())
	svc.SetRouterAgent(fx.agent)
	rs := svc.RouterServiceForRoot(fx.rootID)
	t.Cleanup(rs.Close)
	store := rs.taskStore()
	t.Cleanup(func() { _ = store.Close() })
	binding, ok, err := svc.ResolveProjectContext(ctx, fx.rootID, fx.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("binding ok=%v err=%v", ok, err)
	}
	// An unrelated corrupt responsibility must not poison this result query.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO project_responsibility_records (action_id,action_no,root_id,project_id,payload_json,created_at,updated_at) SELECT 'unrelated-bad-json',99,root_id,project_id,'{',created_at,updated_at FROM project_responsibility_records WHERE action_id=?`, launched.ActionID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO project_authorized_actions (project_id,node_id,root_id,root_instance,revision,action_id,scope,recorded_at) SELECT project_id,node_id,root_id,root_instance,revision,'unrelated-bad-json',scope,recorded_at FROM project_authorized_actions WHERE action_id=?`, launched.ActionID); err != nil {
		t.Fatal(err)
	}
	result, err := svc.ProjectDialogResult(ctx, binding, msg.ID)
	if err != nil || result.State != ProjectInboxConsumed || result.Body != "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(result.Actions) != 1 || result.Actions[0].ActionID != launched.ActionID || !result.Actions[0].Started || result.Actions[0].RunID != launched.RunID {
		t.Fatalf("action facts: %+v", result.Actions)
	}
	effect, err := NewRouterStore(store.db).RouteLaunchEffect(ctx, launched.ActionID, 0)
	if err != nil || effect == nil || !effect.Started || effect.RunID != launched.RunID {
		t.Fatalf("effect=%+v err=%v", effect, err)
	}
	pending, err := routerReplyLedgerForDB(store.db).PendingUserInputs(ctx, fx.rootID, projectDialogScopeKey(fx.ref.ProjectID, ProjectMainContextKey))
	if err != nil || len(pending) != 1 || pending[0].MessageID != msg.ID {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if _, err := nextProjectDialogMessage(ctx, store, binding); err == nil {
		t.Fatal("consumed input unexpectedly queued for unconditional replay")
	}
	// A recorded action can exist before the launch ledger is created.
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE router_launch_effects RENAME TO router_launch_effects_test_hidden`); err != nil {
		t.Fatal(err)
	}
	recorded, err := svc.ProjectDialogResult(ctx, binding, msg.ID)
	if err != nil || len(recorded.Actions) != 1 || recorded.Actions[0].Started {
		t.Fatalf("recorded without launch table=%+v err=%v", recorded.Actions, err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE router_launch_effects_test_hidden RENAME TO router_launch_effects`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE router_launch_effects RENAME COLUMN started TO started_hidden`); err != nil {
		t.Fatal(err)
	}
	failed, err := svc.ProjectDialogResult(ctx, binding, msg.ID)
	if err == nil || len(failed.Actions) != 0 {
		t.Fatalf("launch query failure: %+v err=%v", failed, err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE router_launch_effects RENAME COLUMN started_hidden TO started`); err != nil {
		t.Fatal(err)
	}
	// A payload that points to a different binding must not be attributed to this message.
	if _, err := store.db.ExecContext(ctx, `UPDATE project_responsibility_records SET payload_json=json_set(payload_json,'$.binding_generation',999) WHERE action_id=?`, launched.ActionID); err != nil {
		t.Fatal(err)
	}
	mismatched, err := svc.ProjectDialogResult(ctx, binding, msg.ID)
	if err != nil || len(mismatched.Actions) != 0 {
		t.Fatalf("mismatched action facts=%+v err=%v", mismatched.Actions, err)
	}
	// Restore the original binding after the negative control.
	if _, err := store.db.ExecContext(ctx, `UPDATE project_responsibility_records SET payload_json=json_set(payload_json,'$.binding_generation',?) WHERE action_id=?`, binding.Revision, launched.ActionID); err != nil {
		t.Fatal(err)
	}
	// Restart a real dispatcher and deliver another message. Its completion proves
	// the scan ran; the old consumed message must not invoke the model again.
	var calls atomic.Int32
	fx.agent.mu.Lock()
	fx.agent.run = func(_ context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		calls.Add(1)
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "later answer"}, nil
	}
	fx.agent.mu.Unlock()
	life, cancel = context.WithCancel(ctx)
	done = make(chan error, 1)
	go func() { done <- rs.ServeProjectDialog(life, binding) }()
	input := lcDeltaUser("后续消息", "restart-next", "reply-restart-next", "main")
	input.RootID, input.Ref = fx.rootID, fx.ref
	next, _, err := svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool {
		r, e := store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(next.ID))
		return e == nil && r.State == ProjectInboxProcessed
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatcher: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("model calls after restart = %d", calls.Load())
	}
	if _, err := svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectDialogAlreadyConsumed) {
		t.Fatalf("direct replay: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("direct replay invoked model: %d", calls.Load())
	}
	runs, err := store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
	if err != nil || len(runs) != 1 || runs[0].ID != launched.RunID {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}
