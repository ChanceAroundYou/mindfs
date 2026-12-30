package kanban

import (
	"context"
	"testing"
	"time"
)

func postPilotDedupMessage(t *testing.T, f *lcDialogActionFixture, source, timeline, client string) ProjectDialogMessage {
	t.Helper()
	in := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, ContextKey: ProjectMainContextKey,
		OwnerID: ProjectMainContextKey, Body: "请提出工作流", Origin: ProjectDialogOriginUser,
		Source: source, Timeline: timeline, ClientMessageID: client}
	msg, _, err := f.svc.PostProjectDialogMessage(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestProjectPilotProposalDedup(t *testing.T) {
	ctx := context.Background()
	f := newLCDialogActionFixture(t, "pilot-dedup", nil)
	taskID := f.tasks["task-a"]
	binding := f.binds["main"]
	call := func(msg ProjectDialogMessage) (bool, error) {
		return f.rs.preparePilotTaskProposal(ctx, binding, &ProjectContextRunInput{dialog: &msg, TurnID: "dialog:" + msg.ID})
	}
	t.Run("ordinary pending fallback and non-pilot are untouched", func(t *testing.T) {
		for _, msg := range []ProjectDialogMessage{
			postPilotDedupMessage(t, f, "workspace", "task-"+taskID, "pilot-ordinary-source"),
			postPilotDedupMessage(t, f, "pilot", "task-"+taskID, "ordinary-client"),
			postPilotDedupMessage(t, f, "pilot", "task-"+taskID, "pilot-pending-no-action"),
		} {
			skipped, err := call(msg)
			if err != nil || skipped {
				t.Fatalf("skipped=%t err=%v", skipped, err)
			}
			r, err := f.store.ProjectInbox().GetReceipt(ctx, "dialog:"+msg.ID)
			if err != nil || r.State != ProjectInboxReceived {
				t.Fatalf("receipt=%+v err=%v", r, err)
			}
		}
	})
	t.Run("existing active run retires exact pilot", func(t *testing.T) {
		graph := WorkflowDefinition{RootID: f.rootID, Nodes: []WorkflowNode{{ID: "notify", Kind: NodeKindNotify, Params: map[string]any{"message": "ready"}}}}
		if err := f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "pilot-active-run", TaskID: taskID, Graph: graph}); err != nil {
			t.Fatal(err)
		}
		msg := postPilotDedupMessage(t, f, "pilot", "task-"+taskID, "pilot-active-run")
		skipped, err := call(msg)
		if err != nil || !skipped {
			t.Fatalf("skipped=%t err=%v", skipped, err)
		}
		r, err := f.store.ProjectInbox().GetReceipt(ctx, "dialog:"+msg.ID)
		delta, deltaErr := projectDialogDeltaMessages(ctx, f.store.db, binding.RootID, binding.ProjectID, binding.ContextKey, msg.Sequence-1, msg.Sequence+1)
		if deltaErr != nil || len(delta) != 0 {
			t.Fatalf("retired proposal leaked into next turn: %v %v", delta, deltaErr)
		}
		if err != nil || r.State != ProjectInboxProcessed || r.ProcessEvidence != projectPilotSkippedEvidencePrefix+msg.ID {
			t.Fatalf("receipt=%+v err=%v", r, err)
		}
	})
	t.Run("pending startup approval retires exact pilot", func(t *testing.T) {
		taskID := f.tasks["task-b"]
		ask := pendingAskApprovalInput()
		ask.ID, ask.TaskID, ask.RootID = "pilot-start-approval", taskID, f.rootID
		ask.Source, ask.Kind, ask.ActionKind = PendingAskSourceActionGate, PendingAskKindApproval, PendingAskActionProjectStartWorkflow
		ask.CreatedAt = time.Now().UTC()
		if _, err := NewPendingAskStore(f.store.db).CreatePendingAsk(ctx, ask); err != nil {
			t.Fatal(err)
		}
		msg := postPilotDedupMessage(t, f, "pilot", "task-"+taskID, "pilot-pending-approval")
		skipped, err := call(msg)
		if err != nil || !skipped {
			t.Fatalf("skipped=%t err=%v", skipped, err)
		}
		r, err := f.store.ProjectInbox().GetReceipt(ctx, "dialog:"+msg.ID)
		if err != nil || r.State != ProjectInboxProcessed {
			t.Fatalf("receipt=%+v err=%v", r, err)
		}
	})
}
