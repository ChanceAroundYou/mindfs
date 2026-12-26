package kanban

import (
	"context"
	"database/sql"
	"errors"
)

// TaskWakeDiagnostic reflects only durable wake ledger facts, not acceptance of work.
type TaskWakeDiagnostic struct {
	Registration    string `json:"registration"`
	EventType       string `json:"event_type"`
	RunID           string `json:"run_id,omitempty"`
	CurrentRun      bool   `json:"current_run"`
	Target          string `json:"target"`
	Delivery        string `json:"delivery"`
	RetryReason     string `json:"retry_reason,omitempty"`
	DeliveryRequest string `json:"delivery_request,omitempty"`
	DeliveryTurn    string `json:"delivery_turn,omitempty"`
	DeliveredAt     string `json:"delivered_at,omitempty"`
	Processing      string `json:"processing"`
}

func (s *Service) TaskWakeDiagnostic(ctx context.Context, root, task string, target TaskWakeTarget) (*TaskWakeDiagnostic, error) {
	if !target.valid() {
		return nil, nil
	}
	store, err := s.taskStore(root)
	if err != nil {
		return nil, err
	}
	if err = store.ProjectWait().ensure(); err != nil {
		return nil, err
	}
	d := &TaskWakeDiagnostic{Registration: "inactive", EventType: "unknown", Target: "unknown", Delivery: "unknown", Processing: "unknown"}
	var active int
	err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id WHERE w.root_id=? AND c.source_kind='task_change' AND c.source_id=? AND w.owner_ref=? AND w.session_key=? AND w.target_json=? AND w.task_id='' AND w.paused=0 AND w.status='waiting')`, root, task, "task-wake:"+target.UserID, target.SessionKey, taskWakeRoute).Scan(&active)
	if err != nil {
		return nil, err
	}
	if active != 0 {
		d.Registration = "waiting"
	}
	var status, failure, current, turn, completed string
	err = store.db.QueryRowContext(ctx, `SELECT q.reason,q.run_id,q.status,q.last_error,q.claimed_by,q.completed_at,COALESCE(e.runflow_id,'')
 FROM project_wait_wakeups q JOIN project_waits w ON w.wait_id=q.wait_id
 JOIN tasks t ON t.root_id=w.root_id AND t.id=q.source_id
 LEFT JOIN task_execution_engines e ON e.task_id=t.id
 WHERE w.root_id=? AND q.source_kind='task_change' AND q.source_id=? AND w.owner_ref=? AND w.session_key=? AND w.target_json=? AND w.task_id=''
 ORDER BY q.created_at DESC,q.rowid DESC LIMIT 1`, root, task, "task-wake:"+target.UserID, target.SessionKey, taskWakeRoute).Scan(&d.EventType, &d.RunID, &status, &failure, &turn, &completed, &current)
	if errors.Is(err, sql.ErrNoRows) {
		if active == 0 {
			return nil, nil
		}
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	switch d.EventType {
	case "success", "review", "task_failed", "awaiting_user", "task_error", "run_failed", "recovery_required", "stalled_turn", "stalled_no_progress", "orphaned":
	default:
		d.EventType = "unknown"
	}
	d.CurrentRun = d.RunID != "" && d.RunID == current
	switch status {
	case "pending":
		d.Delivery = "pending"
		d.Registration = "triggered"
	case "claimed":
		d.Delivery = "claimed"
		d.Registration = "triggered"
	case "done":
		d.Delivery = "delivered"
		d.DeliveryRequest = turn
		d.DeliveredAt = completed
	case "cancelled":
		d.Delivery = "cancelled"
	case "failed":
		d.Delivery = "failed"
	}
	if failure != "" {
		switch failure {
		case "delivery held":
			d.RetryReason = "delivery_held"
		default:
			d.RetryReason = "delivery_unavailable"
		}
	}
	if turn != "" {
		receipt, e := store.ProjectInbox().GetReceipt(ctx, turn)
		if e == nil && receipt.RootID == root {
			d.Target = "project_session"
			switch receipt.State {
			case ProjectInboxReceived, ProjectInboxConsumed:
				d.Delivery = "received"
			case ProjectInboxProcessed:
				d.Delivery = "delivered"
				d.Processing = "processed"
			}
			d.DeliveryTurn = receipt.TurnID
		}
	}
	return d, nil
}
