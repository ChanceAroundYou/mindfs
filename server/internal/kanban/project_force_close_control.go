package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A later cancellation proves the target is closed, never that the old
// instruction was executed. Keep both the approval and the claim unknown.
type cancelledTargetControl struct {
	Approval   string           `json:"approval_id"`
	Action     string           `json:"action_id"`
	Operation  string           `json:"operation"`
	Status     PendingAskStatus `json:"status"`
	Run        string           `json:"run_id"`
	Node       string           `json:"node_run_id"`
	Generation int64            `json:"execution_gen"`
	CancelSeq  int64            `json:"cancel_seq"`
	Basis      string           `json:"basis"`
}

func cancelledTargetControls(ctx context.Context, q messageQueueExecer, t Task, user string) ([]cancelledTargetControl, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+pendingAskColumns+" FROM pending_asks WHERE task_id=? AND status='execution_unknown' ORDER BY id", t.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []PendingAsk
	for rows.Next() {
		a, err := scanPendingAsk(rows)
		if err != nil {
			return nil, err
		}
		asks = append(asks, a)
	}
	if err := rows.Err(); err != nil || len(asks) == 0 {
		return nil, err
	}
	// All reads use the same executor. Inside the archive transaction even a
	// newly unknown second action must qualify before any changes are made.
	route, ok, err := loadCutoverRecordTx(ctx, q, t.RootID, t.ID)
	if err != nil {
		return nil, err
	}
	if !ok || route.phase != ProjectCutoverPhaseActive || route.owner != ProjectCutoverSideProject {
		return nil, ErrProjectActionNotAuthorized
	}
	run, err := projectBoundRunFrom(ctx, q, t.ID)
	if err != nil {
		return nil, err
	}
	var audit []cancelledTargetControl
	for _, a := range asks {
		blocked := func(reason string) error {
			return fmt.Errorf("%w: unsettled_action (%s): %s", ErrWorkflowTurnActive, a.ID, reason)
		}
		if run == nil || a.Kind != PendingAskKindApproval || a.ActionKind != "project.control_node" ||
			a.RootID != t.RootID || user == "" || a.UserID != user || a.DecidedUserID != user ||
			!ProjectDecisionActorValid(a) || a.ExecutionClaimToken == "" || a.ExecutionClaimedAt == nil ||
			a.ExecutionUnknownAt == nil || (a.RunflowID != "" && a.RunflowID != run.ID) {
			return nil, blocked("control_identity")
		}
		snap, err := loadProjectActionSnapshotFrom(ctx, q, a.DecisionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, blocked("missing_snapshot")
		}
		if err != nil {
			return nil, err
		}
		var p projectCloseoutProposal
		if json.Unmarshal([]byte(snap.Payload), &p) != nil || a.ActionPrecondition["snapshot_hash"] != projectPayloadHash(snap.Payload) ||
			p.Kind != "control_node" || p.Decision != snap.DecisionID || p.Version != snap.ExpectedVersion || p.Generation != route.generation ||
			p.Ref != route.binding.Ref || p.Owner != route.binding.OwnerID || p.Args.TaskID != t.ID || p.Args.RunID != run.ID || p.Args.ActionSeq == nil ||
			p.Args.NodeRunID == "" || p.Decision == "" {
			return nil, blocked("snapshot_binding")
		}
		action := p.actionID()
		if a.ActionPayload["action_id"] != action || a.DecisionID != ProjectActionIntentRequestID(action) {
			return nil, blocked("action_identity")
		}
		claim, ok, err := loadCutoverClaimTx(ctx, q, t.RootID, t.ID, action)
		if err != nil {
			return nil, err
		}
		if !ok || claim.State != ProjectCutoverClaimUnknown || !sameCutoverClaimIdentity(claim, route.owner, route.generation, projectCutoverBindingDigest(route.binding)) ||
			claim.BindingRevision != p.Ref.Revision || (claim.RunID != "" && claim.RunID != run.ID) {
			return nil, blocked("claim_binding")
		}
		var seq, gen int64
		var created string
		err = q.QueryRowContext(ctx, `SELECT e.seq,n.execution_gen,e.created_at FROM runflow_nodes n
 JOIN runflow_events e ON e.run_id=n.run_id AND e.node_id=n.node_id AND e.node_run_id=n.id
 WHERE n.run_id=? AND n.id=? AND n.status='cancelled' AND n.finished_at=e.created_at
 AND e.type=? ORDER BY e.seq DESC LIMIT 1`, run.ID, p.Args.NodeRunID, WorkflowEventNodeCancelled).Scan(&seq, &gen, &created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, blocked("missing_cancellation")
		}
		if err != nil {
			return nil, err
		}
		cancelled, err := time.Parse(time.RFC3339Nano, created)
		if err != nil || seq < 1 || claim.CreatedAt.IsZero() {
			return nil, blocked("cancellation_order")
		}
		basis := "cancellation_after_claims"
		if !cancelled.After(*a.ExecutionClaimedAt) || !cancelled.After(claim.CreatedAt) {
			if !cancelled.Before(*a.ExecutionClaimedAt) || !cancelled.Before(claim.CreatedAt) ||
				a.ExecutionUnknownAt.Before(*a.ExecutionClaimedAt) || a.ExecutionUnknownAt.Before(claim.CreatedAt) ||
				(p.Args.Operation != "resume" && p.Args.Operation != "reconcile") {
				return nil, blocked("cancellation_order")
			}
			var decisionMatches, deliveryExists bool
			err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_decisions WHERE project_id=? AND decision_id=? AND kind=? AND request_id=? AND payload_json=?)`, p.Ref.ProjectID, p.Decision, "project_"+p.Kind, p.Decision+":decision", snap.Payload).Scan(&decisionMatches)
			if err != nil {
				return nil, err
			}
			if !decisionMatches {
				return nil, blocked("decision_mismatch")
			}
			present, err := projectExecTablePresent(ctx, q, "project_interrupt_actions")
			if err != nil {
				return nil, err
			}
			if present {
				err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_interrupt_actions WHERE root_id=? AND task_id=? AND decision_id=?)`, t.RootID, t.ID, action).Scan(&deliveryExists)
				if err != nil {
					return nil, err
				}
				if deliveryExists {
					return nil, blocked("unexpected_delivery_ledger")
				}
			}
			row, err := scanRunflowNode(q.QueryRowContext(ctx, "SELECT "+runflowNodeColumns+" FROM runflow_nodes WHERE id=? AND run_id=?", p.Args.NodeRunID, run.ID))
			if err != nil {
				return nil, blocked("target_changed")
			}
			stamp, err := projectControlTargetStamp(run, *row)
			if err != nil {
				return nil, err
			}
			if stamp != p.Stamp {
				return nil, blocked("target_changed")
			}
			nodes, err := listRunflowNodes(ctx, q, run.ID)
			if err != nil {
				return nil, err
			}
			if workflowLatestTopLevelRunflowNodes(nodes)[row.NodeID].ID != row.ID {
				return nil, blocked("target_replaced")
			}
			var later bool
			err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events WHERE run_id=? AND node_id=? AND (seq>? OR (node_run_id=? AND type=? AND seq<?)))`, run.ID, row.NodeID, seq, row.ID, WorkflowEventNodeCancelled, seq).Scan(&later)
			if err != nil {
				return nil, err
			}
			if later {
				return nil, blocked("target_events_after_cancellation")
			}
			basis = "cancellation_before_claims"
		}
		switch p.Args.Operation {
		case "interrupt", "send":
			// These commands have a separate dispatch ledger. The corresponding
			// attempt must have stopped dispatching and still match the target.
			kind := RouterActionInterruptNode
			if p.Args.Operation == "send" {
				kind = RouterActionSendToNode
			}
			var ended bool
			err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_interrupt_actions i
 JOIN runflow_nodes n ON n.id=i.runflow_node_id AND n.node_id=i.node_id AND n.execution_gen=i.execution_gen
  AND n.binding_version=i.binding_version AND n.session_key=i.session_key
 WHERE i.root_id=? AND i.task_id=? AND i.decision_id=? AND i.action_seq=? AND i.action_kind=?
  AND n.run_id=? AND n.id=? AND i.state IN ('unknown','failed','stale','delivered','settled_noop'))`,
				t.RootID, t.ID, action, *p.Args.ActionSeq, kind, run.ID, p.Args.NodeRunID).Scan(&ended)
			if err != nil {
				return nil, err
			}
			if !ended {
				return nil, blocked("delivery_not_settled")
			}
		case "resume", "reconcile":
			// No separate dispatch ledger. The later cancellation closes the target.
		default:
			return nil, blocked("unsupported_control")
		}
		audit = append(audit, cancelledTargetControl{Approval: a.ID, Action: action, Operation: p.Args.Operation, Status: a.Status, Run: run.ID, Node: p.Args.NodeRunID, Generation: gen, CancelSeq: seq, Basis: basis})
	}
	return audit, nil
}
