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

type projectReconcileItem struct {
	Task       string `json:"task"`
	ApprovalID string `json:"approval_id"`
}

// Each item takes the same turn lock and validates the original receipt
// exactly as a single reconciliation. Never submit the original effect.
func reconcileProjectBatch(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, args projectCloseoutArgs) (string, error) {
	items := args.Management.Actions
	if len(items) < 1 || len(items) > 10 || !reflect.DeepEqual(args, projectCloseoutArgs{Management: &projectManagement{Op: "reconcile_actions", Actions: items}}) {
		return "", ErrProjectActionSubmitInvalid
	}
	if !turn.LiveProjectOwner(ctx) {
		return "", ErrProjectActionNotAuthorized
	}
	out := make([]map[string]any, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		row := map[string]any{"task": item.Task, "approval_id": item.ApprovalID, "started": false}
		out = append(out, row)
		if item.Task == "" || !projectHintID(item.ApprovalID) {
			row["state"] = "invalid"
			continue
		}
		if seen[item.ApprovalID] {
			row["state"] = "duplicate"
			continue
		}
		seen[item.ApprovalID] = true
		raw, err := json.Marshal(projectCloseoutArgs{Task: item.Task, Management: &projectManagement{Op: "reconcile_action", ApprovalID: item.ApprovalID}})
		if err != nil {
			return "", err
		}
		reply, err := executeProjectCloseout(ctx, turn, store, pilot, "manage", raw)
		switch {
		case errors.Is(err, ErrProjectActionNotAuthorized), errors.Is(err, ErrProjectDialogActionNotPiloted):
			row["state"] = "denied"
		case err != nil || !json.Valid([]byte(reply)):
			row["state"] = "unavailable"
		default:
			row["state"] = "receipt"
			row["result"] = json.RawMessage(reply)
		}
	}
	return marshalRouterToolJSON(map[string]any{"items": out})
}
