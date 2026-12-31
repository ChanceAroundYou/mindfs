package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Resolve selectors before deriving the action identity, so aliases name the
// same task. Only explicitly supplied business fields enter the automatic seq.
func prepareCloseoutSelector(ctx context.Context, store *TaskStore, turn *ProjectContextTurn, kind string, a *projectCloseoutArgs) error {
	selector := strings.TrimSpace(a.Task)
	if selector == "" {
		selector = strings.TrimSpace(a.TaskID)
	}
	if selector == "" || kind == "control_run" && a.RunID == "" {
		return ErrProjectActionSubmitInvalid
	}
	id, err := resolveProjectSelector(ctx, store, turn, selector)
	if err != nil {
		return err
	}
	if strings.TrimSpace(a.Task) != "" && strings.TrimSpace(a.TaskID) != "" {
		return ErrProjectActionSubmitInvalid
	}
	a.TaskID, a.Task = id, ""
	if a.ActionSeq == nil {
		seq := projectAutoSeq(struct {
			Kind string              `json:"kind"`
			Args projectCloseoutArgs `json:"args"`
		}{kind, *a})
		a.ActionSeq = &seq
	}
	return nil
}

func applyCloseoutDefaults(ctx context.Context, svc *Service, store *TaskStore, kind string, a *projectCloseoutArgs) error {
	run, err := projectBoundRun(ctx, store, a.TaskID)
	if err != nil {
		return err
	}
	if a.RunID == "" {
		if turn, ok := ProjectContextTurnFromContext(ctx); !ok || !turn.matchesObservedRun(kind, a.TaskID, run) {
			return fmt.Errorf("%w: 请用 project_tasks 重新核对当前 Run 和 revision", ErrProjectCutoverTargetMismatch)
		}
		a.RunID = runIDOf(run)
	}
	if kind == "control_node" && a.NodeRunID == "" {
		return resolveObservedWorker(ctx, store, run, a)
	}
	if kind != "request_repair" {
		return nil
	}
	if run == nil || run.ID != a.RunID {
		return ErrProjectActionSubmitInvalid
	}
	if a.NodeRunID == "" {
		rows, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
		var ids []string
		for nodeID, row := range workflowLatestTopLevelRunflowNodes(rows) {
			node, ok := workflowNodeByID(run.Graph, nodeID)
			if ok && node.Kind == NodeKindAgent {
				ids = append(ids, row.ID)
			}
		}
		if len(ids) != 1 {
			return fmt.Errorf("project closeout: specify node_run_id; found %d top-level agent nodes", len(ids))
		}
		a.NodeRunID = ids[0]
	}
	if a.RepairSource == nil {
		row, err := store.RunflowNodeByID(ctx, a.NodeRunID)
		if err != nil {
			return err
		}
		node, ok := workflowNodeByID(run.Graph, row.NodeID)
		if row.RunID == run.ID && row.LoopPath == "" && ok && node.Kind == NodeKindAgent && projectDependencyBlocked(row) {
			return nil
		}
		task, err := readAcceptanceTask(ctx, store, a.TaskID)
		if err != nil {
			return err
		}
		a.RepairSource, err = projectReadRepairSource(ctx, svc, store, task, run)
		if err != nil {
			return err
		}
	}
	return nil
}

// On replay, omitted values belong to the frozen request, not today's Run.
func restoreCloseoutDefaults(p *projectCloseoutProposal, saved projectCloseoutProposal) error {
	if p.Args.RunID == "" {
		p.Args.RunID = saved.Args.RunID
	}
	if p.Kind == "control_node" && p.Args.NodeRunID == "" {
		p.Args.NodeRunID = saved.Args.NodeRunID
	}
	if p.Kind == "request_repair" {
		if p.Args.NodeRunID == "" {
			p.Args.NodeRunID = saved.Args.NodeRunID
		}
		if p.Args.RepairSource == nil {
			p.Args.RepairSource = saved.Args.RepairSource
		}
	}
	return normalizeProjectCloseout(p.Kind, &p.Args)
}

func priorCloseoutReceipt(ctx context.Context, store *TaskStore, p projectCloseoutProposal, user string) (string, bool, error) {
	id := p.actionID()
	a, err := NewPendingAskStore(store.db).GetPendingAskByDecisionID(ctx, ProjectActionIntentRequestID(id))
	if errors.Is(err, ErrPendingAskNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	snap, err := loadProjectActionSnapshot(ctx, store, a.DecisionID)
	if err != nil {
		return "", true, err
	}
	var saved projectCloseoutProposal
	if err := json.Unmarshal([]byte(snap.Payload), &saved); err != nil {
		return "", true, err
	}
	if err := restoreCloseoutDefaults(&p, saved); err != nil {
		return "", true, err
	}
	p.Stamp = saved.Stamp
	p.HasWriteReceipt, p.RoutineEdit = saved.HasWriteReceipt, saved.RoutineEdit
	// An already executed owner action may be read back after the same turn
	// advanced. This branch returns a receipt only, never a new execution.
	if a.Status == PendingAskStatusExecuted && a.DecidedBy == PendingAskActorController && ProjectDecisionActorValid(a) && p.Version > saved.Version && saved.Version == snap.ExpectedVersion {
		p.Version = saved.Version
	}
	if !reflect.DeepEqual(saved, p) || a.ActionKind != "project."+p.Kind || a.UserID != user || a.TaskID != p.Args.TaskID ||
		a.RootID != p.Ref.RootID || a.ActionPayload["action_id"] != id || a.ActionPrecondition["snapshot_hash"] != projectPayloadHash(snap.Payload) {
		return "", true, ErrProjectActionSubmitConflict
	}
	state := string(a.Status)
	switch a.Status {
	case PendingAskStatusPending:
		state = "approval_requested"
	case PendingAskStatusExecuted:
		state = "processed"
	}
	reply, err := closeoutResponse(&projectApprovalRequested{ApprovalID: a.ID, ActionID: id, TaskID: a.TaskID}, state, a.Status == PendingAskStatusExecuted, p.Args.RunID)
	return reply, true, err
}
