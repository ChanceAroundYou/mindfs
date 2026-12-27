package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// Project Router 第十三批（G-WTQ）：显式试点缺授权时只落待核对请求，
// 不授予权限、不自行启动，离线仍可按稳定请求号查明。

func lcExpectedActionGraphDigest(t *testing.T, rootID, message string) string {
	t.Helper()
	graph, err := sanitizeRouterGraph(&WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "notify", Kind: NodeKindNotify, Params: map[string]any{"message": message},
	}}})
	if err != nil {
		t.Fatalf("sanitize graph: %v", err)
	}
	graph.RootID = rootID
	return WorkflowGraphHash(*graph)
}

func lcActionIntentToolScript(t *testing.T, fx **lcDialogActionFixture,
	argsFn func(*lcDialogActionFixture) map[string]any,
	errs *[]error) func(context.Context, RouterAgentRequest) (RouterAgentResult, error) {
	t.Helper()
	return func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			*errs = append(*errs, err)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		_, callErr := lcInvokeActionTool(ctx, tool, argsFn(*fx))
		*errs = append(*errs, callErr)
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
}

func TestLCProjectActionIntent(t *testing.T) {
	t.Run("unauthorized pilot persists pending intent without granting or starting", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var errs []error
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				errs = append(errs, err)
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "intent-needs-auth")
			args["authorized"] = true
			args["action_id"] = "pact-forged"
			args["actor_id"] = "model-actor"
			args["scope"] = projectActionScopeStartWorkflow
			args["graph_digest"] = "model-digest"
			_, callErr := lcInvokeActionTool(ctx, tool, args)
			errs = append(errs, callErr)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_action_intent_pending", script)
		fx.switchTaskToProject(t, "task-a")
		pilot := fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "intent-1", "未授权试点")
		fx.serveProjectDialog(t, msg)
		if len(errs) != 1 || errs[0] == nil {
			t.Fatalf("tool errors=%v, want one denial", errs)
		}
		derived := fx.dialogActionID(msg.ID, 0)
		lcRequireActionErr(t, errs[0], ErrProjectActionNotAuthorized,
			"action_id="+derived, "scope="+projectActionScopeStartWorkflow, "reason=no_matching_authorization")
		for _, forged := range []string{"pact-forged", "model-actor", "model-digest"} {
			if strings.Contains(errs[0].Error(), forged) {
				t.Fatalf("model-supplied %q leaked into denial: %v", forged, errs[0])
			}
		}
		lcRequireNoWrites(t, fx.mustActionState(t), 0)

		ctx := context.Background()
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		requestID := ProjectActionIntentRequestID(derived)
		intent, ok, err := own.ProjectActionIntent(ctx, requestID)
		if err != nil || !ok {
			t.Fatalf("load intent ok=%t err=%v", ok, err)
		}
		wantDigest := lcExpectedActionGraphDigest(t, fx.rootID, "intent-needs-auth")
		if intent.RequestID != requestID || intent.ActionID != derived ||
			intent.Scope != projectActionScopeStartWorkflow || intent.ActorID != pilot.ActorID ||
			intent.TaskID != fx.tasks["task-a"] || intent.CutoverGeneration != 2 ||
			intent.GraphDigest != wantDigest || intent.ActionSeq != 0 ||
			intent.ProjectID != fx.ref.ProjectID || intent.NodeID != fx.ref.NodeID ||
			intent.RootID != fx.rootID || intent.RootInstance != fx.ref.RootInstance ||
			intent.Revision != fx.ref.Revision || intent.State != projectForwardPending || intent.Delivered {
			t.Fatalf("intent=%+v, want actor=%s digest=%s", intent, pilot.ActorID, wantDigest)
		}
		if intents, err := own.ListProjectActionIntents(ctx, fx.ref.ProjectID); err != nil || len(intents) != 1 {
			t.Fatalf("intents=%+v err=%v, want 1", intents, err)
		}
		fresh, ok, err := NewProjectOwnership(fx.store, fx.ref.NodeID, nil).ProjectActionIntent(ctx, requestID)
		if err != nil || !ok || fresh != intent {
			t.Fatalf("offline intent=%+v ok=%t err=%v, want %+v", fresh, ok, err, intent)
		}
	})

	t.Run("same intent replay stays one pending request and offline remains queryable", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var errs []error
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				errs = append(errs, err)
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "intent-replay")
			for i := 0; i < 2; i++ {
				_, callErr := lcInvokeActionTool(ctx, tool, args)
				errs = append(errs, callErr)
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_action_intent_replay", script)
		fx.switchTaskToProject(t, "task-a")
		pilot := fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "intent-replay-1", "重复未授权试点")
		fx.serveProjectDialog(t, msg)
		if len(errs) != 2 {
			t.Fatalf("tool errors=%v, want two denials", errs)
		}
		for _, err := range errs {
			lcRequireActionErr(t, err, ErrProjectActionNotAuthorized, "reason=no_matching_authorization")
		}
		ctx := context.Background()
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		derived := fx.dialogActionID(msg.ID, 0)
		requestID := ProjectActionIntentRequestID(derived)
		if intents, err := own.ListProjectActionIntents(ctx, fx.ref.ProjectID); err != nil || len(intents) != 1 {
			t.Fatalf("intents=%+v err=%v, want 1", intents, err)
		}
		seq := 0
		_, offlineErr := own.RequestProjectActionAuthorization(ctx, fx.ref, ProjectActionRequest{
			RequestID: requestID, ActionID: derived, Scope: projectActionScopeStartWorkflow,
			ActorID: pilot.ActorID, TaskID: fx.tasks["task-a"], CutoverGeneration: 2, PilotExpiresNS: pilot.ExpiresAt.UnixNano(),
			GraphDigest: lcExpectedActionGraphDigest(t, fx.rootID, "intent-replay"), ActionSeq: &seq,
		})
		if !errors.Is(offlineErr, ErrProjectPrimaryUnavailable) {
			t.Fatalf("offline re-request err=%v, want ErrProjectPrimaryUnavailable", offlineErr)
		}
		got, ok, err := own.ProjectActionIntent(ctx, requestID)
		if err != nil || !ok || got.State != projectForwardPending || got.Delivered {
			t.Fatalf("offline intent=%+v ok=%t err=%v", got, ok, err)
		}
	})

	t.Run("same action id different graph conflicts and keeps original intent", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var errs []error
		script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				errs = append(errs, err)
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			}
			for _, msg := range []string{"intent-graph-a", "intent-graph-b"} {
				_, callErr := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], msg))
				errs = append(errs, callErr)
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx = newLCDialogActionFixture(t, "proj_action_intent_graph_conflict", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "intent-graph-1", "同号异图")
		fx.serveProjectDialog(t, msg)
		if len(errs) != 2 || errs[0] == nil || errs[1] == nil {
			t.Fatalf("tool errors=%v, want denial then conflict", errs)
		}
		lcRequireActionErr(t, errs[0], ErrProjectActionNotAuthorized, "reason=no_matching_authorization")
		lcRequireActionErr(t, errs[1], ErrProjectActionSubmitConflict, ErrProjectRequestConflict.Error())
		ctx := context.Background()
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		got, ok, err := own.ProjectActionIntent(ctx, ProjectActionIntentRequestID(fx.dialogActionID(msg.ID, 0)))
		if err != nil || !ok {
			t.Fatalf("load intent ok=%t err=%v", ok, err)
		}
		if got.GraphDigest != lcExpectedActionGraphDigest(t, fx.rootID, "intent-graph-a") {
			t.Fatalf("intent digest=%s, want original graph", got.GraphDigest)
		}
		if intents, err := own.ListProjectActionIntents(ctx, fx.ref.ProjectID); err != nil || len(intents) != 1 {
			t.Fatalf("intents=%+v err=%v, want 1", intents, err)
		}
	})

	t.Run("same action id changed target conflicts", func(t *testing.T) {
		fx := newLCDialogActionFixture(t, "proj_action_intent_target_conflict", nil)
		fx.switchTaskToProject(t, "task-a")
		fx.switchTaskToProject(t, "task-b")
		pilotA := fx.registerPilot(t, "task-a", 2)
		pilotB := &ProjectDialogActionPilot{
			ActorID: pilotA.ActorID, RootID: fx.rootID, ProjectID: fx.ref.ProjectID,
			RootInstance: fx.ref.RootInstance, TaskID: fx.tasks["task-b"],
			BindingRevision: fx.ref.Revision, CutoverGeneration: 2,
			ExpiresAt: time.Now().UTC().Add(time.Hour),
		}
		main := fx.mainBinding(t)
		turn := &ProjectContextTurn{
			RootID: fx.rootID, ProjectID: fx.ref.ProjectID, ContextKey: ProjectMainContextKey,
			OwnerID: main.OwnerID, Ref: fx.ref,
		}
		actionID := DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
			RootID: fx.rootID, ProjectID: fx.ref.ProjectID, ContextKey: ProjectMainContextKey,
			DecisionID: "dialog:target-conflict:action:0", ActionSeq: 0,
		})
		ctx := context.Background()
		first, err := recordProjectActionAuthorizationIntent(ctx, fx.store, turn, actionID, projectActionIntentContext{
			Pilot: pilotA, TaskID: fx.tasks["task-a"], GraphDigest: "digest-same",
			ActionSeq: 0, CutoverGeneration: 2,
		})
		if err != nil || first.TaskID != fx.tasks["task-a"] {
			t.Fatalf("first intent=%+v err=%v", first, err)
		}
		_, conflictErr := recordProjectActionAuthorizationIntent(ctx, fx.store, turn, actionID, projectActionIntentContext{
			Pilot: pilotB, TaskID: fx.tasks["task-b"], GraphDigest: "digest-same",
			ActionSeq: 0, CutoverGeneration: 2,
		})
		lcRequireActionErr(t, conflictErr, ErrProjectActionSubmitConflict, ErrProjectRequestConflict.Error())
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		got, ok, err := own.ProjectActionIntent(ctx, ProjectActionIntentRequestID(actionID))
		if err != nil || !ok || got.TaskID != fx.tasks["task-a"] {
			t.Fatalf("intent after conflict=%+v ok=%t err=%v", got, ok, err)
		}
	})

	t.Run("legacy action request serialization stays compatible", func(t *testing.T) {
		legacy := ProjectActionRequest{
			RequestID: "req-legacy", ActionID: "pact-legacy", Scope: projectActionScopeStartWorkflow,
		}
		raw, err := json.Marshal(legacy)
		if err != nil {
			t.Fatalf("marshal legacy: %v", err)
		}
		want := `{"RequestID":"req-legacy","ActionID":"pact-legacy","Scope":"` + projectActionScopeStartWorkflow + `"}`
		if string(raw) != want {
			t.Fatalf("legacy json=%s, want %s", raw, want)
		}
		seq := 0
		extended := ProjectActionRequest{
			RequestID: "req-ext", ActionID: "pact-ext", Scope: projectActionScopeStartWorkflow,
			ActorID: "op", TaskID: "task-a", CutoverGeneration: 2,
			GraphDigest: "digest", ActionSeq: &seq,
		}
		rawExt, err := json.Marshal(extended)
		if err != nil {
			t.Fatalf("marshal extended: %v", err)
		}
		for _, part := range []string{
			`"ActorID":"op"`, `"TaskID":"task-a"`, `"CutoverGeneration":2`,
			`"GraphDigest":"digest"`, `"ActionSeq":0`,
		} {
			if !strings.Contains(string(rawExt), part) {
				t.Fatalf("extended json=%s missing %s", rawExt, part)
			}
		}
		fx := newLCDialogActionFixture(t, "proj_action_intent_legacy", nil)
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		ref, err := own.RequestProjectActionAuthorization(context.Background(), fx.ref, legacy)
		if !errors.Is(err, ErrProjectPrimaryUnavailable) || ref.State != projectForwardPending {
			t.Fatalf("legacy request ref=%+v err=%v", ref, err)
		}
		if strings.Contains(ref.PayloadJSON, "ActorID") || strings.Contains(ref.PayloadJSON, "ActionSeq") {
			t.Fatalf("legacy payload grew fields: %s", ref.PayloadJSON)
		}
		got, ok, err := own.ProjectActionIntent(context.Background(), legacy.RequestID)
		if err != nil || !ok || got.ActionID != legacy.ActionID || got.Scope != legacy.Scope ||
			got.ActionSeq != 0 || got.ActorID != "" || got.TaskID != "" || got.State != projectForwardPending {
			t.Fatalf("legacy intent=%+v ok=%t err=%v", got, ok, err)
		}
	})

	t.Run("confirmed stop keeps revocation gate and records no intent", func(t *testing.T) {
		var fx *lcDialogActionFixture
		var errs []error
		script := lcActionIntentToolScript(t, &fx, func(f *lcDialogActionFixture) map[string]any {
			return lcNotifyActionArgs(0, f.tasks["task-a"], "intent-revoked")
		}, &errs)
		fx = newLCDialogActionFixture(t, "proj_action_intent_revoked", script)
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "intent-revoked-1", "已停止动作")
		actionID := fx.dialogActionID(msg.ID, 0)
		own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
		if _, err := own.RequestProjectStop(context.Background(), fx.ref, ProjectStopRequest{
			RequestID: "stop-intent", ActionID: actionID,
			TargetNodeID: fx.ref.NodeID, TargetRootID: fx.ref.RootID, Reachable: true,
		}); err != nil {
			t.Fatalf("insert confirmed stop: %v", err)
		}
		fx.serveProjectDialog(t, msg)
		if len(errs) != 1 || errs[0] == nil {
			t.Fatalf("tool errors=%v, want one denial", errs)
		}
		lcRequireActionErr(t, errs[0], ErrProjectActionStopped,
			"action_id="+actionID, "reason=confirmed_stop")
		lcRequireNoWrites(t, fx.mustActionState(t), 0)
		if intents, err := own.ListProjectActionIntents(context.Background(), fx.ref.ProjectID); err != nil || len(intents) != 0 {
			t.Fatalf("intents=%+v err=%v, want none for confirmed stop", intents, err)
		}
	})
}

func TestLCProjectActionIntentAfterApproval(t *testing.T) {
	var fx *lcDialogActionFixture
	var msgID string
	var errs []error
	script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		call := func(body string) {
			_, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], body))
			errs = append(errs, err)
		}
		call("original")
		if _, err := fx.authorizeDialogAction(ctx, msgID, 0); err != nil {
			return RouterAgentResult{}, err
		}
		call("different")
		call("original")
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
	fx = newLCDialogActionFixture(t, "proj_intent_after_approval", script)
	fx.switchTaskToProject(t, "task-a")
	fx.registerPilot(t, "task-a", 2)
	msg := fx.postMessage(t, "intent-approved", "check approved graph")
	msgID = msg.ID
	fx.serveProjectDialog(t, msg)
	if len(errs) != 3 || !errors.Is(errs[0], ErrProjectActionNotAuthorized) || !errors.Is(errs[1], ErrProjectActionSubmitConflict) || errs[2] != nil || fx.mustActionState(t).Runflows != 1 {
		t.Fatalf("expected pending, graph conflict, original started once: %v", errs)
	}
}
