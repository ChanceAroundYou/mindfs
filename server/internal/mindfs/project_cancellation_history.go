package mindfs

import (
	"context"
	"encoding/json"
	"time"
)

// Older node_cancelled payloads carry only a reason. The preceding attempt,
// the in-place CAS (previous_status, previous_output, binding) and the retry
// receipt must agree before treating a second cancellation as a distinct one.
func projectCancellationHistory(ctx context.Context, q messageQueueExecer, row RunflowNode, final int64) (int64, string, error) {
	var prior, count int64
	var later bool
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0),COUNT(*),
 EXISTS(SELECT 1 FROM runflow_events WHERE run_id=? AND (node_id=? OR node_run_id=?) AND seq>?)
 FROM runflow_events WHERE run_id=? AND (node_id=? OR node_run_id=?) AND type=? AND seq<?`,
		row.RunID, row.NodeID, row.ID, final, row.RunID, row.NodeID, row.ID, WorkflowEventNodeCancelled, final).Scan(&prior, &count, &later)
	if err != nil {
		return 0, "", err
	}
	if later {
		return 0, "target_events_after_cancellation", nil
	}
	if count == 0 {
		return 0, "", nil
	}
	if count != 1 || prior < 1 || row.ExecutionGen < 1 {
		return 0, "cancellation_history", nil
	}

	// Include the immediately preceding generation witness. Never infer an
	// execution number from seq, timestamps or the current row alone.
	rows, err := q.QueryContext(ctx, `SELECT seq,type,node_id,node_run_id,payload_json,created_at FROM runflow_events
 WHERE run_id=? AND (node_id=? OR node_run_id=?) AND seq>=COALESCE((
 SELECT MAX(seq) FROM runflow_events WHERE run_id=? AND node_run_id=? AND seq<? AND type IN ('node_started','node_queued','node_retried','node_requeued','node_restored','node_status_set')),?)
 ORDER BY seq`, row.RunID, row.NodeID, row.ID, row.RunID, row.ID, prior, prior)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	var old, queued, retried, done, correction bool
	var last, retryAt time.Time
	var priorReason string
	for rows.Next() {
		var seq int64
		var kind, node, id, raw, at string
		if err := rows.Scan(&seq, &kind, &node, &id, &raw, &at); err != nil {
			return 0, "", err
		}
		if node != row.NodeID || id != row.ID {
			return 0, "cancellation_history", nil
		}
		var p struct {
			Gen             *int64                   `json:"execution_gen"`
			Binding         *int64                   `json:"binding_version"`
			PreviousSession *string                  `json:"previous_session_key"`
			PreviousStatus  string                   `json:"previous_status"`
			PreviousOutput  struct{ Reason *string } `json:"previous_output"`
			Session         string                   `json:"session_key"`
			Mode            string                   `json:"session_mode"`
			Rebind, Unbind  bool
			Reason          *string
			Status          string
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			return 0, "cancellation_history", nil
		}
		stamp, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || stamp.Before(last) || ((seq == prior || seq == final) && stamp.Equal(last)) {
			return 0, "cancellation_order", nil
		}
		last = stamp
		gen := row.ExecutionGen
		if seq <= prior {
			gen--
		}
		if p.Gen != nil && *p.Gen != gen {
			return 0, "cancellation_generation", nil
		}
		if seq < prior {
			switch kind {
			case WorkflowEventNodeQueued, WorkflowEventNodeRetried, WorkflowEventNodeStarted:
				if p.Gen == nil {
					return 0, "cancellation_generation", nil
				}
				old = true
			case WorkflowEventNodeSessionBound:
				if p.Gen == nil || p.Rebind || p.Unbind || p.Session != row.SessionKey {
					return 0, "cancellation_binding", nil
				}
			case WorkflowEventNodeWorktreeBound, WorkflowEventNodeAgentDone:
			default:
				return 0, "cancellation_history", nil
			}
			continue
		}
		if kind == WorkflowEventNodeCancelled {
			if p.Reason == nil {
				return 0, "cancellation_history", nil
			}
			if seq == prior {
				if !old && p.Gen == nil {
					return 0, "cancellation_generation", nil
				}
				priorReason = *p.Reason
			} else if seq == final {
				if row.Output["reason"] != *p.Reason {
					return 0, "cancellation_history", nil
				}
				done = true
			}
			continue
		}
		if p.Gen == nil {
			return 0, "cancellation_generation", nil
		}
		switch kind {
		case projectCorrectionFactEvent:
			if correction || queued || retried {
				return 0, "cancellation_history", nil
			}
			correction = true
		case WorkflowEventNodeQueued:
			// Project retries record retried first in the same transaction.
			// Ordinary retries append it after the queue transaction.
			if retried && (!correction || !stamp.Equal(retryAt)) {
				return 0, "cancellation_order", nil
			}
			if queued || p.PreviousStatus != RunflowNodeCancelled || p.Status != RunflowNodePending || p.PreviousOutput.Reason == nil || *p.PreviousOutput.Reason != priorReason {
				return 0, "cancellation_history", nil
			}
			if p.Binding == nil || *p.Binding != row.BindingVersion || p.PreviousSession == nil || *p.PreviousSession != row.SessionKey {
				return 0, "cancellation_binding", nil
			}
			queued = true
		case WorkflowEventNodeRetried:
			if retried {
				return 0, "cancellation_history", nil
			}
			if p.Mode != RouterSessionModeContinue || row.SessionKey == "" {
				return 0, "cancellation_binding", nil
			}
			retried, retryAt = true, stamp
		default:
			return 0, "cancellation_history", nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	if !queued || !retried || !done {
		return 0, "cancellation_history", nil
	}
	return prior, "", nil
}
