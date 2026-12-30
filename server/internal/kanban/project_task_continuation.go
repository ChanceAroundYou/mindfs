package kanban

import (
	"context"
	"database/sql"
	"errors"
)

type projectContinuationBlocker struct {
	NodeID    string `json:"node_id"`
	NodeRunID string `json:"node_run_id"`
	Reason    string `json:"reason"`
	NextStep  string `json:"next_step"`
}

// attachProjectContinuation uses one read-only transaction for the historical
// unsourced-repair fence. Execution repeats every check under its writer lock.
func attachProjectContinuation(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, progress, out map[string]any) {
	counts, _ := progress["nodes"].(map[string]int)
	if counts["parked"] == 0 {
		return
	}
	current, err := projectBoundRun(ctx, store, task.ID)
	if err != nil || current == nil || current.ID != run.ID || current.Revision != run.Revision {
		return
	}
	rows, err := store.ListOpenRunflowNodes(ctx, run.ID)
	if err != nil {
		return
	}
	globalReason, globalStep := "", ""
	if err := guardOtherRunningRuns(ctx, store.db, run); err != nil {
		if errors.Is(err, ErrRunflowNodeNotActionable) {
			globalReason, globalStep = "other_run_active", "wait for the active node in the other Run to settle"
		} else {
			return
		}
	}
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{TaskID: task.ID, Kind: PendingAskKindQuestion})
	if err != nil {
		return
	}
	if len(asks) > 0 {
		globalReason, globalStep = "unanswered_question", "answer the open task question before requesting continuation"
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return
	}
	defer tx.Rollback()
	gateReason, gateStep := "", ""
	if err := guardUnsourcedReviewRepairTx(ctx, tx, run, true); err != nil {
		if errors.Is(err, errProjectRepairNoNewFact) {
			gateReason, gateStep = "review_or_owner_gate", "inspect the prior review and owner receipt; continue only when the existing blocked attempt remains authorized"
		} else {
			return
		}
	}
	var targets []map[string]string
	var blockers []projectContinuationBlocker
	for _, node := range rows {
		if !projectDependencyBlocked(node) || !projectNodeRunID(node.ID) || !projectHintID(node.NodeID) {
			continue
		}
		if len(targets)+len(blockers) >= projectCloseoutHintNodeLimit {
			out["continuations_truncated"] = true
			break
		}
		reason, next, err := inspectProjectContinuation(ctx, svc, tx, run, node, rows, gateReason, gateStep, globalReason, globalStep)
		if err != nil {
			blockers = append(blockers, projectContinuationBlocker{node.NodeID, node.ID, "unavailable", "retry the task snapshot before acting"})
			continue
		}
		if reason != "" {
			blockers = append(blockers, projectContinuationBlocker{node.NodeID, node.ID, reason, next})
			continue
		}
		targets = append(targets, map[string]string{"node_id": node.NodeID, "node_run_id": node.ID})
	}
	if len(blockers) > 0 {
		out["continuation_blockers"] = blockers
	}
	if len(targets) > 0 {
		out["continuations"] = targets
		out["next_action"] = "project_request_repair"
		out["next_step"] = "select one blocked node_run_id and provide a continuation instruction; for existing work request handoff only"
	} else if len(blockers) > 0 {
		out["next_action"] = "inspect_nodes"
		out["next_step"] = "review the listed node blockers and resolve each stated condition before requesting continuation"
	}
}

func inspectProjectContinuation(ctx context.Context, svc *Service, tx *sql.Tx, run *Runflow, target RunflowNode, open []RunflowNode, gateReason, gateStep, globalReason, globalStep string) (string, string, error) {
	node, ok := workflowNodeByID(run.Graph, target.NodeID)
	if target.RunID != run.ID || target.LoopPath != "" || !ok || node.Kind != NodeKindAgent {
		return "node_not_actionable", "inspect the current node record and Run binding", nil
	}
	if globalReason != "" {
		return globalReason, globalStep, nil
	}
	if !projectRepairOpenAllowed(run, target, open, svc.sessionRunning) {
		return "run_has_open_nodes", "resolve other active or waiting Run nodes before requesting continuation", nil
	}
	if target.SessionKey != "" && svc.sessionRunning(target.SessionKey) {
		return "session_active", "wait for the node session to stop before requesting continuation", nil
	}
	if target.SessionKey != "" {
		belongs, err := workflowNodeHasSession(ctx, tx, run.ID, target.NodeID, target.SessionKey)
		if err != nil {
			return "", "", err
		}
		if !belongs {
			return "session_mismatch", "inspect the node session binding before acting", nil
		}
	}
	if gateReason != "" {
		return gateReason, gateStep, nil
	}
	prior, effects, err := projectUnsourcedPriorTx(ctx, tx, run, target, true)
	if err != nil {
		return "", "", err
	}
	if prior > 0 || effects > 0 {
		return "new_fact_required", "inspect the prior correction receipt and cite a new verified fact before repeating it", nil
	}
	return "", "", nil
}
