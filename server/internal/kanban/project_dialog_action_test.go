package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func lcRequireActionErr(t *testing.T, err error, target error, substrings ...string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err=%v, want errors.Is(%v)", err, target)
	}
	for _, want := range substrings {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err=%q does not contain %q", err.Error(), want)
		}
	}
}

func lcRequireNoWrites(t *testing.T, snap lcDialogActionSnapshot, wantAuthorized int) {
	t.Helper()
	want := lcDialogActionSnapshot{Authorized: wantAuthorized}
	if snap != want {
		t.Fatalf("action state=%+v, want %+v", snap, want)
	}
}

func TestLCProjectDialogAction(t *testing.T) {
	t.Run("non-piloted switched dialog hides tool and writes nothing", func(t *testing.T) {
		fx := newLCDialogActionFixture(t, "proj_dialog_action_hide", nil)
		fx.switchTaskToProject(t, "task-a")
		fx.postAndServe(t, "hide-1", "先看状态")
		if fx.sawTool() {
			t.Fatalf("non-piloted dialog exposed %q", projectActionToolName)
		}
		status := fx.svc.ProjectDialogActionPilotStatus(context.Background(), fx.mainBinding(t))
		if status.Piloted || status.Eligible || status.Reason != "project task binding unavailable" {
			t.Fatalf("status=%+v, want project task binding unavailable", status)
		}
		lcRequireNoWrites(t, fx.mustActionState(t), 0)
	})

	t.Run("task binding uses real adapter, replay and read-only", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var msgID string
		var discoverErr, firstErr, replayErr, diffErr error
		var first, replay lcActionToolReply
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "pilot-graph-a")
			first, firstErr = lcInvokeActionTool(ctx, tool, args)
			if firstErr == nil {
				replay, replayErr = lcInvokeActionTool(ctx, tool, args)
				_, diffErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "pilot-graph-b"))
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_happy", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "pilot-1", "启动已试点任务")
		msgID = msg.ID
		authorizedID := fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if !fx.sawTool() || discoverErr != nil {
			t.Fatalf("tool exposed=%t discoverErr=%v", fx.sawTool(), discoverErr)
		}
		if firstErr != nil {
			t.Fatalf("first action: %v", firstErr)
		}
		wantDecision := "dialog:" + msgID + ":action:0"
		if first.ActionID != authorizedID || first.DecisionID != wantDecision ||
			!first.Recorded || !first.Started || first.RunID == "" || first.TaskID != fx.tasks["task-a"] {
			t.Fatalf("first reply=%+v, want action=%s decision=%s", first, authorizedID, wantDecision)
		}
		ctx := context.Background()
		runs, err := fx.store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
		if err != nil || len(runs) != 1 {
			t.Fatalf("runflows len=%d err=%v, want 1", len(runs), err)
		}
		run, err := fx.store.RunflowByID(ctx, first.RunID)
		if err != nil || run.TaskID != fx.tasks["task-a"] {
			t.Fatalf("run lookup=%+v err=%v", run, err)
		}
		effect, err := NewRouterStore(fx.store.db).RouteLaunchEffect(ctx, first.ActionID, 0)
		if err != nil || effect == nil || !effect.Started || effect.RunID != first.RunID {
			t.Fatalf("launch effect=%+v err=%v, want started %s", effect, err, first.RunID)
		}
		if replayErr != nil {
			t.Fatalf("replay: %v", replayErr)
		}
		if replay.ActionID != first.ActionID || replay.RunID != first.RunID || !replay.Started {
			t.Fatalf("replay reply=%+v, want same action/run %+v", replay, first)
		}
		lcRequireActionErr(t, diffErr, ErrProjectActionSubmitConflict)
		runs, err = fx.store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
		if err != nil || len(runs) != 1 {
			t.Fatalf("runflows after replay/conflict len=%d err=%v", len(runs), err)
		}
		before := fx.mustActionState(t)
		if before != (lcDialogActionSnapshot{Decisions: 1, Authorized: 1, Responsibility: 1, Runflows: 1}) {
			t.Fatalf("state after submit=%+v", before)
		}
		adapter, err := newProjectRunflowActionExecutor(fx.svc, fx.store, fx.rootID)
		if err != nil {
			t.Fatalf("production adapter: %v", err)
		}
		evidence, err := adapter.Lookup(ctx, first.ActionID)
		if err != nil || evidence.State != ProjectActionExecutionStarted || evidence.ActionID != first.ActionID ||
			evidence.RunID != first.RunID {
			t.Fatalf("lookup evidence=%+v err=%v", evidence, err)
		}
		status := fx.svc.ProjectDialogActionPilotStatus(ctx, fx.mainBinding(t))
		if !status.Piloted || !status.Eligible || status.TaskID != fx.tasks["task-a"] ||
			status.CutoverGeneration != 2 || status.Reason != "" {
			t.Fatalf("pilot status=%+v", status)
		}
		if after := fx.mustActionState(t); after != before {
			t.Fatalf("read-only lookup/status changed state: before=%+v after=%+v", before, after)
		}
	})

	t.Run("unauthorized pilot denies with traceable reason and cannot self-certify", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var msgID string
		var discoverErr, deniedErr, authErr, retryErr, snapErr error
		var deniedSnap lcDialogActionSnapshot
		var retry lcActionToolReply
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "needs-auth")
			args["authorized"] = true
			args["action_id"] = "pact-forged"
			args["scope"] = projectActionScopeStartWorkflow
			_, deniedErr = lcInvokeActionTool(ctx, tool, args)
			deniedSnap, snapErr = fx.actionState(ctx)
			_, authErr = fx.authorizeDialogAction(ctx, msgID, 0)
			retry, retryErr = lcInvokeActionTool(ctx, tool, args)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_unauthorized", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "no-auth-1", "未经授权启动")
		msgID = msg.ID
		derivedID := fx.dialogActionID(msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if discoverErr != nil || deniedErr == nil {
			t.Fatalf("discoverErr=%v deniedErr=%v", discoverErr, deniedErr)
		}
		lcRequireActionErr(t, deniedErr, ErrProjectActionNotAuthorized,
			"action_id="+derivedID, "scope="+projectActionScopeStartWorkflow, "reason=no_matching_authorization")
		if strings.Contains(deniedErr.Error(), "pact-forged") {
			t.Fatalf("model-supplied action_id leaked into denial: %v", deniedErr)
		}
		if snapErr != nil {
			t.Fatalf("snapshot after denial: %v", snapErr)
		}
		lcRequireNoWrites(t, deniedSnap, 0)
		if authErr != nil || retryErr != nil {
			t.Fatalf("after external authorization authErr=%v retryErr=%v", authErr, retryErr)
		}
		if retry.ActionID != derivedID || !retry.Started || retry.RunID == "" || retry.TaskID != fx.tasks["task-a"] {
			t.Fatalf("retry reply=%+v, want action=%s", retry, derivedID)
		}
		got := fx.mustActionState(t)
		if got != (lcDialogActionSnapshot{Decisions: 1, Authorized: 1, Responsibility: 1, Runflows: 1}) {
			t.Fatalf("state after authorized retry=%+v", got)
		}
	})

	t.Run("frozen task hides tool and denies mid-turn call", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var discoverErr, freezeErr, toolErr error
		var freezeState ProjectCutoverState
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			co := fx.store.ProjectCutover()
			freezeState, freezeErr = co.Freeze(ctx, ProjectCutoverRequest{
				RootID: fx.rootID, TaskID: fx.tasks["task-a"], Binding: fx.binds["task-a"], ExpectedGeneration: 2,
			})
			if freezeErr == nil {
				_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "frozen"))
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_frozen", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "frozen-1", "触发动作")
		fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if !fx.sawTool() || discoverErr != nil {
			t.Fatalf("tool exposed=%t discoverErr=%v", fx.sawTool(), discoverErr)
		}
		if freezeErr != nil || freezeState.Phase != ProjectCutoverPhaseFrozen || freezeState.Generation != 3 {
			t.Fatalf("freeze state=%+v err=%v", freezeState, freezeErr)
		}
		lcRequireActionErr(t, toolErr, ErrProjectCutoverFrozen, "phase=frozen")
		lcRequireNoWrites(t, fx.mustActionState(t), 1)

		hidden := newLCDialogActionFixture(t, "proj_dialog_action_frozen_hide", nil)
		hidden.switchTaskToProject(t, "task-a")
		if _, err := hidden.store.ProjectCutover().Freeze(context.Background(), ProjectCutoverRequest{
			RootID: hidden.rootID, TaskID: hidden.tasks["task-a"],
			Binding: hidden.binds["task-a"], ExpectedGeneration: 2,
		}); err != nil {
			t.Fatalf("freeze hidden fixture: %v", err)
		}
		hidden.registerPilot(t, "task-a", 2)
		hidden.postAndServe(t, "frozen-2", "冻结后回合")
		if hidden.sawTool() {
			t.Fatalf("frozen dialog exposed %q", projectActionToolName)
		}
		status := hidden.svc.ProjectDialogActionPilotStatus(context.Background(), hidden.mainBinding(t))
		if status.Eligible || !strings.Contains(status.Reason, "phase=frozen") {
			t.Fatalf("frozen status=%+v, want phase=frozen reason", status)
		}
		lcRequireNoWrites(t, hidden.mustActionState(t), 0)
	})

	t.Run("rollback denies mid-turn call and hides next turn", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var discoverErr, freezeErr, rollbackErr, toolErr, secondDiscoverErr error
		calls := 0
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			calls++
			if calls > 1 {
				_, secondDiscoverErr = lcFindActionTool(req)
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			co := fx.store.ProjectCutover()
			_, freezeErr = co.Freeze(ctx, ProjectCutoverRequest{
				RootID: fx.rootID, TaskID: fx.tasks["task-a"], Binding: fx.binds["task-a"], ExpectedGeneration: 2,
			})
			if freezeErr == nil {
				_, rollbackErr = co.RollbackToLegacy(ctx, ProjectCutoverRequest{
					RootID: fx.rootID, TaskID: fx.tasks["task-a"], Binding: fx.binds["task-a"], ExpectedGeneration: 3,
				})
			}
			if rollbackErr == nil {
				_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "rolled-back"))
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_rollback", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "rollback-1", "回退中触发")
		fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if !fx.sawTool() || discoverErr != nil || freezeErr != nil || rollbackErr != nil {
			t.Fatalf("exposed=%t discoverErr=%v freezeErr=%v rollbackErr=%v",
				fx.sawTool(), discoverErr, freezeErr, rollbackErr)
		}
		lcRequireActionErr(t, toolErr, ErrProjectCutoverWrongOwner, "owner=legacy")
		lcRequireNoWrites(t, fx.mustActionState(t), 1)
		status := fx.svc.ProjectDialogActionPilotStatus(context.Background(), fx.mainBinding(t))
		if status.Eligible || !strings.Contains(status.Reason, "owner=legacy") {
			t.Fatalf("rollback status=%+v, want owner=legacy reason", status)
		}
		fx.postAndServe(t, "rollback-2", "回退后新回合")
		if secondDiscoverErr == nil || fx.toolSeenCount() != 1 {
			t.Fatalf("second discoverErr=%v toolSeen=%d, want tool hidden on next turn", secondDiscoverErr, fx.toolSeenCount())
		}
		lcRequireNoWrites(t, fx.mustActionState(t), 1)
	})

	t.Run("confirmed stop keeps traceable denial and original revocation gate", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var msgID string
		var discoverErr, deniedErr, authErr, retryErr, snapErr error
		var deniedSnap lcDialogActionSnapshot
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "revoked")
			_, deniedErr = lcInvokeActionTool(ctx, tool, args)
			deniedSnap, snapErr = fx.actionState(ctx)
			_, authErr = fx.authorizeDialogAction(ctx, msgID, 0)
			_, retryErr = lcInvokeActionTool(ctx, tool, args)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_revoked", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "revoke-1", "已确认停止的动作")
		msgID = msg.ID
		actionID := fx.dialogActionID(msg.ID, 0)
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		if _, err := own.RequestProjectStop(context.Background(), fx.ref, ProjectStopRequest{
			RequestID: "stop-confirmed-dialog", ActionID: actionID,
			TargetNodeID: fx.ref.NodeID, TargetRootID: fx.ref.RootID, Reachable: true,
		}); err != nil {
			t.Fatalf("insert confirmed stop: %v", err)
		}
		fx.serveProjectDialog(t, msg)
		if discoverErr != nil || deniedErr == nil {
			t.Fatalf("discoverErr=%v deniedErr=%v", discoverErr, deniedErr)
		}
		lcRequireActionErr(t, deniedErr, ErrProjectActionStopped,
			"action_id="+actionID, "scope="+projectActionScopeStartWorkflow, "reason=confirmed_stop")
		if snapErr != nil {
			t.Fatalf("snapshot after stop denial: %v", snapErr)
		}
		lcRequireNoWrites(t, deniedSnap, 0)
		if authErr != nil {
			t.Fatalf("record authorization: %v", authErr)
		}
		lcRequireActionErr(t, retryErr, ErrProjectActionSubmitRevoked)
		got := fx.mustActionState(t)
		if got.Decisions != 1 || got.Authorized != 1 || got.Responsibility != 0 || got.Runflows != 0 {
			t.Fatalf("state after revocation gate=%+v", got)
		}
	})

	t.Run("dependency check still rejects before execute", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var discoverErr, depErr error
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "needs-dependency")
			args["depends_on"] = []string{"pact-missing-dependency"}
			_, depErr = lcInvokeActionTool(ctx, tool, args)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_dependency", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "dep-1", "依赖未满足")
		fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if discoverErr != nil {
			t.Fatalf("discover: %v", discoverErr)
		}
		lcRequireActionErr(t, depErr, ErrProjectActionSubmitDependency)
		got := fx.mustActionState(t)
		if got.Decisions != 1 || got.Authorized != 1 || got.Responsibility != 0 || got.Runflows != 0 {
			t.Fatalf("state after dependency rejection=%+v", got)
		}
	})

	t.Run("non-piloted target and revoked pilot are rejected", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var discoverErr, toolErr error
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				discoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-b"], "other-task"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_dialog_action_target", script)
		fx.switchTaskToProject(t, "task-a")
		fx.switchTaskToProject(t, "task-b")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "target-1", "误指另一任务")
		fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		fx.serveProjectDialog(t, msg)
		if discoverErr != nil {
			t.Fatalf("discover: %v", discoverErr)
		}
		lcRequireActionErr(t, toolErr, ErrProjectDialogActionNotPiloted,
			fx.tasks["task-b"], fx.tasks["task-a"])
		lcRequireNoWrites(t, fx.mustActionState(t), 1)

		var rx *lcDialogActionFixture
		var rxDiscoverErr, rxToolErr error
		rxScript := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				rxDiscoverErr = err
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			_ = rx.svc.SetProjectDialogActionPilot(nil)
			_, rxToolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, rx.tasks["task-a"], "revoked-pilot"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		rx = newLCDialogActionFixture(t, "proj_dialog_action_pilot_revoked", rxScript)
		rx.switchTaskToProject(t, "task-a")
		rx.registerPilot(t, "task-a", 2)
		msg2 := rx.postMessage(t, "revoke-pilot-1", "试点撤销后调用")
		rx.mustAuthorizeDialogAction(t, msg2.ID, 0)
		rx.serveProjectDialog(t, msg2)
		if rxDiscoverErr != nil {
			t.Fatalf("discover revoked pilot: %v", rxDiscoverErr)
		}
		lcRequireActionErr(t, rxToolErr, ErrProjectDialogActionPilotStale, "project binding changed")
		lcRequireNoWrites(t, rx.mustActionState(t), 1)
	})

	t.Run("pilot generation and binding revision must match", func(t *testing.T) {
		staleGen := newLCDialogActionFixture(t, "proj_dialog_action_stale_gen", nil)
		staleGen.switchTaskToProject(t, "task-a")
		staleGen.registerPilot(t, "task-a", 1)
		staleGen.postAndServe(t, "stale-gen-1", "代次过期")
		if staleGen.sawTool() {
			t.Fatalf("stale generation pilot exposed %q", projectActionToolName)
		}
		status := staleGen.svc.ProjectDialogActionPilotStatus(context.Background(), staleGen.mainBinding(t))
		if status.Eligible || !strings.Contains(status.Reason, "want binding generation 1") {
			t.Fatalf("stale generation status=%+v", status)
		}
		lcRequireNoWrites(t, staleGen.mustActionState(t), 0)

		staleRev := newLCDialogActionFixture(t, "proj_dialog_action_stale_rev", nil)
		staleRev.switchTaskToProject(t, "task-a")
		if err := staleRev.svc.SetProjectDialogActionPilot(&ProjectDialogActionPilot{
			ActorID: "operator-dialog-pilot", RootID: staleRev.rootID, ProjectID: staleRev.ref.ProjectID,
			RootInstance: staleRev.ref.RootInstance, TaskID: staleRev.tasks["task-a"],
			BindingRevision: staleRev.ref.Revision + 1, CutoverGeneration: 2,
			ExpiresAt: time.Now().UTC().Add(time.Hour),
		}); err != nil {
			t.Fatalf("set stale pilot: %v", err)
		}
		t.Cleanup(func() { _ = staleRev.svc.SetProjectDialogActionPilot(nil) })
		staleRev.postAndServe(t, "stale-rev-1", "绑定版本过期")
		if staleRev.sawTool() {
			t.Fatalf("stale binding pilot exposed %q", projectActionToolName)
		}
		status = staleRev.svc.ProjectDialogActionPilotStatus(context.Background(), staleRev.mainBinding(t))
		if status.Eligible || status.Piloted || status.TaskID != "" || status.Reason != "project task binding unavailable" {
			t.Fatalf("stale binding status=%+v", status)
		}
		lcRequireNoWrites(t, staleRev.mustActionState(t), 0)
	})
}

func TestLCProjectCodexReadHidesPilotWrite(t *testing.T) { checkReadHidesPilotWrite(t, "codex") }

func TestLCProjectClaudeReadHidesPilotWrite(t *testing.T) { checkReadHidesPilotWrite(t, "claude") }

func checkReadHidesPilotWrite(t *testing.T, adapter string) {
	var exposed []string
	fx := newLCDialogActionFixture(t, "proj_"+adapter+"_pilot_read", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			exposed = append(exposed, tool.Name)
			if tool.Name == "router_read_file" {
				value, err := tool.Handler(ctx, []byte(`{"path":"note.txt"}`))
				if err != nil || !strings.Contains(value, "pilot read evidence") {
					t.Errorf("read: %q %v", value, err)
				}
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	fx.svc.SetRouterConfig(RouterConfig{Agent: adapter, Mode: RouterModeRoute})
	fx.switchTaskToProject(t, "task-a")
	fx.registerPilot(t, "task-a", 2)
	root, err := fx.svc.Roots.GetRoot(fx.rootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("pilot read evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	cap := lcVerifiedReadCap()
	cap.Adapter = adapter
	fx.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: fx.ref.ProjectID, RootInstance: fx.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	msg := fx.postMessage(t, adapter+"-read", "读取文件")
	if _, err := fx.svc.RunProjectDialogTurn(t.Context(), msg, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(exposed) != 15 || !slices.Contains(exposed, "project_tasks") || slices.Contains(exposed, projectActionToolName) || !slices.Contains(exposed, "router_read_file") {
		t.Fatalf("unexpected tool exposure: %v", exposed)
	}
}
