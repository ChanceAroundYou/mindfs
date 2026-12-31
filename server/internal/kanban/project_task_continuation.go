package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type projectContinuationBlocker struct {
	NodeID       string `json:"node_id"`
	NodeRunID    string `json:"node_run_id"`
	Reason       string `json:"reason"`
	NextStep     string `json:"next_step"`
	ExecutionGen int64  `json:"execution_gen"`
	ResultSeq    int64  `json:"result_seq,omitempty"`
}

// attachProjectContinuation uses one read-only transaction for the historical
// unsourced-repair fence. Execution repeats every check under its writer lock.
func attachProjectContinuation(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, progress, out map[string]any) {
	counts, _ := progress["nodes"].(map[string]int)
	if counts["parked"] == 0 {
		return
	}
	globalReason, globalStep := "", ""
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return
	}
	defer tx.Rollback()
	if paused, err := projectFollowthroughStop(ctx, tx, task.ID); err != nil || paused != "" {
		return
	}
	if err = guardOtherRunningRuns(ctx, tx, run); err != nil {
		if !errors.Is(err, ErrRunflowNodeNotActionable) {
			return
		}
		globalReason, globalStep = "other_run_active", "wait for the active node in the other Run to settle"
	}
	var ready, question, action bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND status='pending' AND archived_at=''),
 EXISTS(SELECT 1 FROM pending_asks WHERE task_id=? AND status='pending' AND kind='question'),
 EXISTS(SELECT 1 FROM pending_asks WHERE task_id=? AND kind='approval' AND action_kind LIKE 'project.%'
 AND status IN ('pending','approved','executing','execution_unknown'))`, task.ID, task.ID, task.ID).Scan(&ready, &question, &action)
	if err != nil || !ready {
		return
	}
	if action {
		globalReason, globalStep = "action_unsettled", "verify outstanding approval and execution receipts first"
	}
	if question {
		globalReason, globalStep = "unanswered_question", "answer the open task question before requesting continuation"
	}
	gateReason, gateStep := "", ""
	if err := guardUnsourcedReviewRepairTx(ctx, tx, run, true); err != nil {
		if errors.Is(err, errProjectRepairNoNewFact) {
			gateReason, gateStep = "review_or_owner_gate", "inspect the prior review and owner receipt; cite a new user requirement, verified defect or direct dependency before retrying"
		} else {
			return
		}
	}
	var targets []map[string]any
	current, err := projectBoundRunFrom(ctx, tx, task.ID)
	if err != nil || current == nil || current.ID != run.ID || current.Revision != run.Revision || current.GraphHash != run.GraphHash {
		out["blocked_reason"] = "run_changed"
		return
	}
	all, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return
	}
	latest := workflowLatestTopLevelRunflowNodes(all)
	rows, err := listOpenRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return
	}
	var blockers []projectContinuationBlocker
	for _, node := range rows {
		if node.Status != NodePending || node.PendingReason != "" || !workflowNodeParked(node.Output) || !projectNodeRunID(node.ID) || !projectHintID(node.NodeID) {
			continue
		}
		if len(targets)+len(blockers) >= projectCloseoutHintNodeLimit {
			out["continuations_truncated"] = true
			break
		}
		seq, err := projectNodeResultSeq(ctx, tx, node)
		if err != nil {
			out["blocked_reason"] = "result_unavailable"
			return
		}
		if latest[node.NodeID].ID != node.ID {
			continue
		}
		if !projectDependencyBlocked(node) {
			reason := "parked_result_unverified"
			if node.Output["outcome"] == "silent" {
				reason = "silent_result"
			}
			blockers = append(blockers, projectContinuationBlocker{node.NodeID, node.ID, reason, "inspect the original node session and receipts; do not retry an unverified result", node.ExecutionGen, seq})
			continue
		}
		reason, next, err := inspectProjectContinuation(ctx, svc, tx, run, node, rows, gateReason, gateStep, globalReason, globalStep)
		if err != nil {
			blockers = append(blockers, projectContinuationBlocker{node.NodeID, node.ID, "unavailable", "retry the task snapshot before acting", node.ExecutionGen, seq})
			continue
		}
		target := map[string]any{"node_id": node.NodeID, "node_run_id": node.ID, "execution_gen": node.ExecutionGen, "result_seq": seq}
		if reason == "" || reason == "new_fact_required" || reason == "review_or_owner_gate" {
			if src, ok := projectDependencySource(ctx, tx, run, node, latest); ok {
				target["repair_source"] = src
				reason = ""
			}
		}
		if reason != "" {
			blockers = append(blockers, projectContinuationBlocker{node.NodeID, node.ID, reason, next, node.ExecutionGen, seq})
			continue
		}
		targets = append(targets, target)
	}
	if len(blockers) > 0 {
		out["continuation_blockers"] = blockers
	}
	if len(targets) > 0 {
		out["continuations"] = targets
		out["next_action"] = "project_request_repair"
		out["next_step"] = "verify the blocked node and pass its node_run_id, instruction and any listed repair_source; request only missing work"
	} else if len(blockers) > 0 {
		out["next_action"] = "inspect_nodes"
		out["next_step"] = "inspect each node blocker; use only fresh evidence explicitly linked to this task, a verified counterexample or a newly settled direct dependency"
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

// Only a new direct dependency, validated by the same evidence gate as the
// write, can supply an automatic *suggestion*. Nothing is dispatched here.
func projectDependencySource(ctx context.Context, tx *sql.Tx, run *Runflow, target RunflowNode, latest map[string]RunflowNode) (projectRepairSource, bool) {
	for _, edge := range run.Graph.Edges {
		if edge.To != target.NodeID {
			continue
		}
		dep, ok := latest[edge.From]
		if !ok || dep.Status != RunflowNodeSuccess || !dep.FinishedAt.After(target.FinishedAt) {
			continue
		}
		seq, err := projectNodeResultSeq(ctx, tx, dep)
		if err != nil || seq < 1 {
			continue
		}
		src := projectRepairSource{Kind: "dependency", ID: run.ID, Seq: seq}
		check := context.WithValue(ctx, projectRepairSourceKey{}, src)
		if guardProjectRepairFactTx(check, tx, run, target, time.Time{}) == nil {
			return src, true
		}
	}
	return projectRepairSource{}, false
}
