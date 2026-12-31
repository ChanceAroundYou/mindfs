package mindfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProjectSiblingApprovals(t *testing.T) {
	var f *lcDialogActionFixture
	ctx := context.Background()
	label := "task-a"
	f = newLCDialogActionFixture(t, "project_siblings", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		reply, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, f.tasks[label], label))
		if err != nil {
			return RouterAgentResult{}, err
		}
		if reply.State != "approval_requested" || reply.Started {
			return RouterAgentResult{}, errors.New("missing approval gate")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	})
	user := func() string { return "operator" }
	life := NewPendingAskApprovalLifecycle(f.svc, user)
	f.svc.SetApprovalCreator(life)
	f.svc.SetApprovalUserProvider(user)
	var cards []PendingAsk
	for _, key := range []string{"task-a", "task-b"} {
		label = key
		f.switchTaskToProject(t, label)
		if _, err := f.svc.ProjectPilotRegister(ctx, f.rootID, f.tasks[label], 2, user(), time.Hour); err != nil {
			t.Fatal(err)
		}
		msg := f.postMessage(t, label, "start")
		f.serveProjectDialog(t, msg)
		cards = append(cards, mustResumeAsk(t, f, msg.ID))
	}
	owner := NewProjectOwnership(f.store, f.ref.NodeID, nil)
	for _, ask := range cards {
		a := claimResume(t, life, ask)
		res, err := f.svc.ResumeApprovedProjectAction(ctx, a)
		if err != nil || !res.Started {
			t.Fatalf("%s: %+v %v", a.TaskID, res, err)
		}
		replay, err := f.svc.ResumeApprovedProjectAction(ctx, a)
		if err != nil || res.RunID != replay.RunID {
			t.Fatalf("replay %v %v", replay, err)
		}
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, f.tasks[label])
	if err != nil {
		t.Fatal(err)
	}
	id := state.Binding.OwnerID
	if !owner.OnlyApprovedTaskActions(ctx, f.ref, id, "", 0, 2) || owner.OnlyApprovedTaskActions(ctx, f.ref, id, f.tasks["task-b"], 0, 2) || owner.OnlyApprovedTaskActions(ctx, f.ref, "wrong", "", 0, 2) {
		t.Fatal("approval history boundary")
	}
	if _, err := owner.WriteProjectDecision(ctx, f.ref, ProjectDecisionWrite{DecisionID: "change", RequestID: "change", Kind: "other", PayloadJSON: "{}", ExpectedVersion: 2}); err != nil {
		t.Fatal(err)
	}
	if owner.OnlyApprovedTaskActions(ctx, f.ref, id, "", 0, 3) {
		t.Fatal("general decision silently refreshed authority")
	}
}
