package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func newResumeFixture(t *testing.T, deps ...string) (*lcDialogActionFixture, *PendingAskApprovalLifecycle, PendingAsk) {
	t.Helper()
	var fx *lcDialogActionFixture
	var received lcActionToolReply
	fx = newLCDialogActionFixture(t, "proj_resume", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		args := lcNotifyActionArgs(0, fx.tasks["task-a"], "private-graph")
		if len(deps) > 0 {
			args["depends_on"] = deps
		}
		for range 2 {
			reply, err := lcInvokeActionTool(ctx, tool, args)
			if err != nil {
				return RouterAgentResult{}, err
			}
			if received.ActionID != "" && received.ActionID != reply.ActionID {
				return RouterAgentResult{}, errors.New("approval request changed on replay")
			}
			received = reply
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	fx.switchTaskToProject(t, "task-a")
	p := fx.registerPilot(t, "task-a", 2)
	user := func() string { return p.ActorID }
	life := NewPendingAskApprovalLifecycle(fx.svc, user)
	fx.svc.SetApprovalCreator(life)
	fx.svc.SetApprovalUserProvider(user)
	msg := fx.postMessage(t, "resume", "private-input")
	fx.serveProjectDialog(t, msg)
	if received.ActionID != fx.dialogActionID(msg.ID, 0) || received.State != "approval_requested" || received.Started || received.RunID != "" || received.Recorded || fx.mustActionState(t) != (lcDialogActionSnapshot{}) {
		t.Fatalf("before approval: %+v", received)
	}
	ask := mustResumeAsk(t, fx, msg.ID)
	checkResumeApproval(t, fx, msg.ID, ask)
	return fx, life, ask
}

func mustResumeAsk(t *testing.T, fx *lcDialogActionFixture, msgID string) PendingAsk {
	t.Helper()
	id := ProjectActionIntentRequestID(fx.dialogActionID(msgID, 0))
	ask, err := NewPendingAskStore(fx.store.db).GetPendingAskByDecisionID(context.Background(), id)
	if err != nil || ask.ActionKind != "project.start_workflow" {
		t.Fatalf("after turn: approval missing: %v", err)
	}
	return ask
}

func checkResumeApproval(t *testing.T, fx *lcDialogActionFixture, msgID string, ask PendingAsk) {
	t.Helper()
	id := ask.DecisionID
	ctx := context.Background()
	snap, err := loadProjectActionSnapshot(ctx, fx.store, id)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := loadProjectForwardByRequestID(ctx, fx.store.db, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw)+ref.PayloadJSON, "private-") || !strings.Contains(snap.Payload, "private-graph") {
		t.Fatal("private graph not confined to snapshot")
	}
	if len(ask.ActionPayload) != 2 ||
		ask.ActionPayload["action_id"] != fx.dialogActionID(msgID, 0) ||
		ask.ActionPayload["request_id"] != id ||
		len(ask.ActionPrecondition) != 4 ||
		ask.ActionPrecondition["intent_hash"] != ref.PayloadHash ||
		ask.ActionPrecondition["graph_digest"] != lcExpectedActionGraphDigest(t, fx.rootID, "private-graph") ||
		ask.ActionPrecondition["cutover_generation"] != "2" ||
		ask.ActionPrecondition["snapshot_hash"] != fmt.Sprintf("%x", sha256.Sum256([]byte(snap.Payload))) {
		t.Fatal("approval contract mismatch")
	}
}

func claimResume(t *testing.T, l *PendingAskApprovalLifecycle, a PendingAsk) PendingAsk {
	t.Helper()
	ctx := context.Background()
	_, err := l.DecideTaskApproval(ctx, a.ID, PendingAskDecisionInput{Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: a.UserID})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := l.ClaimTaskApprovalExecution(ctx, a.ID, a.UserID, "test", "claim")
	if err != nil {
		t.Fatal(err)
	}
	return claimed
}

func TestLCProjectActionResume(t *testing.T) {
	t.Run("after turn duplicate and restart", testResumeReplay)
	for _, name := range []string{"claim", "account", "revoked", "renewed", "rebind", "stop", "version", "graph", "unknown", "dependency"} {
		t.Run(name, func(t *testing.T) { testResumeDenied(t, name) })
	}
}

func testResumeReplay(t *testing.T) {
	ctx := context.Background()
	fx, l, a := newResumeFixture(t)
	fake := a
	fake.Status = PendingAskStatusExecuting
	fake.ExecutionClaimToken = "self"
	if _, err := fx.svc.ResumeApprovedProjectAction(ctx, fake); err == nil {
		t.Fatal("unapproved ask accepted")
	}
	a = claimResume(t, l, a)
	res, err := fx.svc.ResumeApprovedProjectAction(ctx, a)
	if err != nil || !res.Started {
		t.Fatalf("resume: %+v %v", res, err)
	}
	again, err := fx.svc.ResumeApprovedProjectAction(ctx, a)
	if err != nil || again.RunID != res.RunID {
		t.Fatalf("duplicate: %+v %v", again, err)
	}
	_, err = l.MarkTaskApprovalExecutionUnknown(ctx, a.ID, PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: "lost reply"})
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewService(fx.svc.Roots)
	store, err := restarted.taskStore(a.RootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	replay, err := restarted.ResumeApprovedProjectAction(ctx, a)
	if err != nil ||
		replay.RunID != res.RunID ||
		fx.mustActionState(t) != (lcDialogActionSnapshot{Decisions: 1, Authorized: 1, Responsibility: 1, Runflows: 1}) {
		t.Fatalf("restart: %+v %v", replay, err)
	}
}

func testResumeDenied(t *testing.T, name string) {
	ctx := context.Background()
	var deps []string
	if name == "dependency" {
		deps = []string{"missing-action"}
	}
	fx, l, a := newResumeFixture(t, deps...)
	a = claimResume(t, l, a)
	own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
	var err error
	switch name {
	case "claim":
		a.ExecutionClaimToken = "other"
	case "account":
		fx.svc.SetApprovalUserProvider(func() string { return "other" })
	case "revoked":
		err = fx.svc.SetProjectDialogActionPilot(nil)
	case "renewed":
		fx.registerPilot(t, "task-a", 2)
	case "rebind":
		fx.registerPilot(t, "task-b", 2)
	case "stop":
		_, err = own.RequestProjectStop(ctx, fx.ref, ProjectStopRequest{RequestID: "stop", ActionID: a.ActionPayload["action_id"].(string), TargetNodeID: fx.ref.NodeID, TargetRootID: fx.rootID, Reachable: true})
	case "version":
		_, err = own.WriteProjectDecision(ctx, fx.ref, ProjectDecisionWrite{DecisionID: "other", RequestID: "other", Kind: "other", PayloadJSON: "{}"})
	case "graph":
		_, err = fx.store.db.ExecContext(ctx, `UPDATE project_action_snapshots SET payload_json=replace(payload_json,'private-graph','changed') WHERE request_id=?`, a.DecisionID)
	case "unknown":
		_, err = l.MarkTaskApprovalExecutionUnknown(ctx, a.ID, PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: "interrupted"})
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = fx.svc.ResumeApprovedProjectAction(ctx, a)
	state := fx.mustActionState(t)
	if err == nil || state.Runflows != 0 || state.Authorized != 0 || state.Responsibility != 0 {
		t.Fatalf("unexpected resume: %+v %v", state, err)
	}
	if name == "unknown" && !errors.Is(err, ErrProjectActionSubmitUnknown) {
		t.Fatal(err)
	}
	if name == "dependency" && !errors.Is(err, ErrProjectActionSubmitDependency) {
		t.Fatal(err)
	}
}
