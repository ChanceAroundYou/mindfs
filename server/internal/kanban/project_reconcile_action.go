package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
)

// Reuse the recovery path for a single approved action. This operation never
// creates a proposal, claims a worker, or replays the original control.
func reconcileProjectAction(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, target ProjectCutoverState, args projectCloseoutArgs) (string, error) {
	id := args.Management.ApprovalID
	want := projectCloseoutArgs{TaskID: args.TaskID, ActionSeq: args.ActionSeq, Management: &projectManagement{Op: "reconcile_action", ApprovalID: id}}
	if !projectHintID(id) || !reflect.DeepEqual(args, want) {
		return "", ErrProjectActionSubmitInvalid
	}
	svc := turn.holder.service
	if !durableDispositionTarget(pilot) || !turn.LiveProjectOwner(ctx) || pilot.ActorID != svc.ApprovalUser() {
		return "", ErrProjectActionNotAuthorized
	}
	asks := NewPendingAskStore(store.db)
	a, err := asks.GetPendingAsk(ctx, id)
	if err != nil || a.RootID != turn.RootID || a.TaskID != args.TaskID || a.UserID != pilot.ActorID || (a.ActionKind != "project.control_node" && a.ActionKind != "project.control_run" && a.ActionKind != "project.request_repair") {
		return "", ErrProjectActionNotAuthorized
	}
	if a.Status == PendingAskStatusExecutionUnknown {
		err = svc.reconcileProjectCloseout(ctx, a, pilot.ActorID, &target)
		if err != nil && !errors.Is(err, ErrProjectActionSubmitUnknown) && !errors.Is(err, ErrPendingAskNotOpen) {
			return "", err
		}
		a, err = asks.GetPendingAsk(ctx, id)
		if err != nil {
			return "", err
		}
	}
	out := map[string]any{"approval_id": id, "task_id": a.TaskID, "status": a.Status, "processed": a.Status == PendingAskStatusExecuted, "started": false}
	switch a.Status {
	case PendingAskStatusExecutionUnknown:
		out["next_step"] = "No conclusive receipt. Do not replay. Inspect the original node events and disposition."
	case PendingAskStatusExecuted:
		out["next_step"] = "Original request processed. Verify worker progress separately."
	case PendingAskStatusFailed:
		out["next_step"] = "Inspect the original failure and current task before taking further action."
	default:
		return "", ErrPendingAskNotOpen
	}
	data, err := json.Marshal(out)
	return string(data), err
}
