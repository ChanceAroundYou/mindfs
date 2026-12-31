package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The same read is repeated in the inbox transaction and just before the
// background turn. A turn receipt is deliberately absent from the input.
type projectRunFact struct {
	generation                                      int64
	actor                                           string
	live                                            []RunflowNode
	reason, version, attempt, legacy, node, summary string
	started, projectAfter                           time.Time
}

func projectRunWakeFact(ctx context.Context, q messageQueueExecer, root, task, runID string, generation int64) (projectRunFact, error) {
	if runID == "" {
		return projectPlanWakeFact(ctx, q, root, task, generation)
	}
	var none projectRunFact
	var fact projectRunFact
	var status string
	err := q.QueryRowContext(ctx, `SELECT t.status,r.generation FROM tasks t JOIN task_execution_engines e ON e.task_id=t.id
 JOIN project_task_routes r ON r.task_id=t.id AND r.root_id=t.root_id
 WHERE t.root_id=? AND t.id=? AND t.archived_at='' AND t.status IN ('pending','running')
 AND e.engine='workflow' AND e.runflow_id=? AND r.phase='active' AND r.owner_side='project'
 AND NOT EXISTS(SELECT 1 FROM pending_asks WHERE task_id=t.id AND status='pending' AND kind='question' AND (runflow_id='' OR runflow_id=e.runflow_id))`, root, task, runID).Scan(&status, &fact.generation)
	if errors.Is(err, sql.ErrNoRows) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	if reason, err := projectFollowthroughStop(ctx, q, task); err != nil || reason != "" {
		return none, err
	}
	run, err := projectBoundRunFrom(ctx, q, task)
	if err != nil {
		return none, err
	}
	if run == nil || run.ID != runID {
		return none, nil
	}
	nodes, err := listRunflowNodes(ctx, q, runID)
	if err != nil {
		return none, err
	}
	// A crash can leave the task header running after the final node CAS.
	// Give normal projection one sweep before surfacing that mismatch.
	if status == StatusRunning {
		var last time.Time
		for _, n := range nodes {
			if n.Status == RunflowNodeRunning {
				fact.live = nodes
				return fact, nil
			}
			if n.FinishedAt.After(last) {
				last = n.FinishedAt
			}
		}
		if last.IsZero() {
			fact.live = nodes
			return fact, nil
		}
		fact.projectAfter = last.Add(30 * time.Second)
	}
	switch run.RunflowStatus(nodes, false) {
	case NodeFail:
		fact.reason = "run_failed"
	case NodeSuccess:
		fact.reason = "review"
	}
	var evidence string
	latest := workflowLatestTopLevelRunflowNodes(nodes)
	var parked []RunflowNode
	for _, n := range run.Graph.Nodes {
		row := latest[n.ID]
		if row.Status != NodePending {
			continue
		}
		if row.PendingReason == RunflowNodePendingReasonRecoveryRequired {
			fact.reason = "recovery_required"
		}
		if outcome, _ := row.Output["outcome"].(string); row.PendingReason == "" && !row.FinishedAt.IsZero() && (outcome == string(WorkflowNodeBlocked) || outcome == string(WorkflowNodeSilent)) {
			parked = append(parked, row)
		}
	}
	// Preserve the pre-existing cursor format and order for failure/recovery.
	if fact.reason != "review" {
		for _, row := range nodes {
			if row.Status == NodeFail || row.PendingReason == RunflowNodePendingReasonRecoveryRequired {
				evidence += row.ID + ";"
			}
		}
	}
	if len(parked) > 0 {
		if fact.reason == "" {
			fact.reason = "node_parked"
		}
		key, err := fact.parkedEvidence(ctx, q, parked, latest)
		if err != nil {
			return none, err
		}
		evidence += key
	}
	// User-authorized operations may settle completely between two sweeps.
	// Policy decisions, proposals and review starts are not a feedback loop.
	if status == StatusPending || fact.reason != "" {
		receipt, err := projectExecutedStep(ctx, q, root, task, runID, generation)
		if err != nil {
			return none, err
		}
		if receipt != "" {
			if fact.reason == "" {
				fact.reason = "action_settled"
			}
			evidence += receipt
		}
	}
	if fact.reason == "" {
		fact.live = nodes
		return fact, nil
	}
	// A lag alert can only ask for projection verification. Keep the original
	// pending cursor intact so completing the projection is actionable once.
	if status == StatusRunning {
		evidence += "\x00task_projection_pending"
		fact.summary = strings.TrimSpace(fact.summary + " task_projection_pending")
	}
	fact.attempt, fact.started = taskWakeExecutionIdentity(nodes)
	fact.legacy = projectPayloadHash(runID + "\x00" + fact.reason + "\x00" + evidence)
	fact.version = fact.legacy
	if fact.attempt != "" {
		fact.version = projectPayloadHash(fact.legacy + "\x00" + fact.attempt)
	}
	return fact, nil
}

// A sibling settling can remove an occupancy fence or supply a direct
// dependency without changing the generation of the parked node.
func (f *projectRunFact) parkedEvidence(ctx context.Context, q queryRower, parked []RunflowNode, latest map[string]RunflowNode) (string, error) {
	var parts []string
	for _, n := range latest {
		if n.Status == NodeSuccess || n.Status == NodeFail || n.Status == NodeSkipped || n.Status == NodeCancelled {
			parts = append(parts, fmt.Sprintf("%q:%d:%s", n.ID, n.ExecutionGen, n.Status))
		}
	}
	for _, n := range parked {
		seq, err := projectNodeResultSeq(ctx, q, n)
		if err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%q:%d:%d:%v", n.ID, n.ExecutionGen, seq, n.Output["outcome"]))
		if f.node == "" && projectNodeRunID(n.ID) {
			f.node = n.ID
			f.summary = fmt.Sprintf("execution_gen=%d result_seq=%d parked=%d", n.ExecutionGen, seq, len(parked))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|"), nil
}

// The first matching receipt is stable even if a duplicate is appended.
// A missing sequence still leaves a visible row, never a repair source.
func projectNodeResultSeq(ctx context.Context, q queryRower, n RunflowNode) (int64, error) {
	kind := WorkflowEventNodeBlocked
	switch {
	case n.Status == NodeSuccess:
		kind = WorkflowEventNodeSucceeded
	case n.Status == NodeFail:
		kind = WorkflowEventNodeFailed
	case n.Output["outcome"] == "silent":
		kind = WorkflowEventNodeSilent
	}
	var seq int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MIN(seq),0) FROM runflow_events
 WHERE run_id=? AND node_id=? AND node_run_id=? AND type=? AND created_at=?
 AND json_valid(payload_json) AND json_type(payload_json,'$.execution_gen')='integer'
 AND json_extract(payload_json,'$.execution_gen')=?`, n.RunID, n.NodeID, n.ID, kind, n.FinishedAt.UTC().Format(time.RFC3339Nano), n.ExecutionGen).Scan(&seq)
	return seq, err
}

func projectFollowthroughStop(ctx context.Context, q queryRower, task string) (string, error) {
	var paused, stopped bool
	err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT type FROM task_events WHERE task_id=?
 AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1),'')='task_paused',
 EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND state IN ('sealed','confirmed') AND (terminal=1 OR kind='cancel_task' OR (kind='stop_run' AND (run_id='' OR run_id=(SELECT runflow_id FROM task_execution_engines WHERE task_id=stop_scopes.task_id)))))`, task, task).Scan(&paused, &stopped)
	if err != nil {
		return "", err
	}
	if stopped {
		return "task_stopped", nil
	}
	if paused {
		return "task_paused", nil
	}
	return "", nil
}

func projectExecutedStep(ctx context.Context, q messageQueueExecer, root, task, run string, generation int64) (string, error) {
	ask, err := scanPendingAsk(q.QueryRowContext(ctx, `SELECT `+pendingAskColumns+` FROM pending_asks
 WHERE root_id=? AND task_id=? AND kind='approval' AND status='executed' AND decided_by='user'
 AND user_id=decided_user_id AND user_id<>'' AND action_kind IN ('project.record_acceptance','project.manage','project.control_node','project.control_run','project.disposition','project.request_repair')
 AND json_valid(execution_result_json) AND json_extract(execution_result_json,'$.run_id')=?
 AND json_extract(action_precondition_json,'$.cutover_generation')=CAST(? AS TEXT)
 ORDER BY executed_at DESC,rowid DESC LIMIT 1`, root, task, run, generation))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if ask.ExecutionResult["processed"] != true || ask.ExecutedAt == nil || !ProjectDecisionActorValid(ask) {
		return "", nil
	}
	snap, err := loadProjectActionSnapshotFrom(ctx, q, ask.DecisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	route, ok, err := loadCutoverRecordTx(ctx, q, root, task)
	if err != nil || !ok || route.generation != generation {
		return "", err
	}
	var p projectCloseoutProposal
	if json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Args.ActionSeq == nil || p.Args.TaskID != task || p.Args.RunID != run ||
		p.Ref != route.binding.Ref || p.Owner != route.binding.OwnerID || p.Generation != generation || p.Version != snap.ExpectedVersion ||
		p.Decision != snap.DecisionID || ask.ActionKind != "project."+p.Kind || ask.ActionPrecondition["snapshot_hash"] != projectPayloadHash(snap.Payload) ||
		ask.ActionPayload["action_id"] != p.actionID() || ask.DecisionID != ProjectActionIntentRequestID(p.actionID()) {
		return "", nil
	}
	if action, ok := ask.ExecutionResult["action_id"]; ok && action != p.actionID() {
		return "", nil
	}
	return ask.ID, nil
}
