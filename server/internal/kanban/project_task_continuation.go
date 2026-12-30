package kanban

import (
	"context"
	"errors"
)

// Only the exact task needs a node-level answer. Reuse the same read-only
// checks as a real request. The action still checks its snapshot at execution.
func attachProjectContinuation(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, progress, out map[string]any) {
	counts, _ := progress["nodes"].(map[string]int)
	if counts["parked"] == 0 {
		return
	}
	rows, err := store.ListOpenRunflowNodes(ctx, run.ID)
	if err != nil {
		return
	}
	var targets []map[string]string
	for _, node := range rows {
		if !projectDependencyBlocked(node) || !projectNodeRunID(node.ID) || !projectHintID(node.NodeID) {
			continue
		}
		args := projectCloseoutArgs{TaskID: task.ID, RunID: run.ID, NodeRunID: node.ID, Instruction: "continue"}
		_, current, _, err := checkProjectCloseout(ctx, svc, store, task.RootID, "request_repair", args)
		if err != nil {
			if errors.Is(err, errProjectRepairNoNewFact) {
				out["next_step"] = "check the prior correction and cite a new verified fact before repeating it"
			}
			continue
		}
		if current == nil || current.Revision != run.Revision {
			return
		}
		targets = append(targets, map[string]string{"node_id": node.NodeID, "node_run_id": node.ID})
		if len(targets) == projectCloseoutHintNodeLimit {
			break
		}
	}
	if len(targets) > 0 {
		out["continuations"] = targets
		out["next_action"] = "project_request_repair"
		out["next_step"] = "select one blocked node_run_id and provide a continuation instruction; for existing work request handoff only"
	}
}
