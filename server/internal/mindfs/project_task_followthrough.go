package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Only announce a wait when its durable source still matches the active
// project, owner and Run. The current inbox receipt is not a future wake.
type projectWaitHint struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Due    int64  `json:"due_unix,omitempty"`
}

var errProjectWakeUnconfirmed = errors.New("unconfirmed project wake")

func projectWaitHints(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow) ([]projectWaitHint, error) {
	if task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return nil, nil
	}
	pilot := svc.taskPilot(task.RootID, task.ID)
	if pilot == nil {
		return nil, nil
	}
	main, ok, err := lookupProjectContext(ctx, store.db, task.RootID, pilot.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		return nil, err
	}
	status := svc.taskPilotStatus(ctx, main, task.ID)
	if !status.Eligible || status.CutoverGeneration != pilot.CutoverGeneration {
		return nil, nil
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	route, ok, err := loadCutoverRecordTx(ctx, tx, task.RootID, task.ID)
	if err != nil || !ok || route.phase != ProjectCutoverPhaseActive || route.owner != ProjectCutoverSideProject ||
		route.generation != status.CutoverGeneration || route.binding.Ref != main.Ref || route.binding.OwnerID != main.OwnerID {
		return nil, err
	}
	current, err := projectBoundRunFrom(ctx, tx, task.ID)
	if err != nil || (current == nil) != (run == nil) {
		return nil, err
	}
	if run != nil && (current.ID != run.ID || current.Revision != run.Revision) {
		return nil, nil
	}
	// A consumed task wake can block the next delivery even before launch.
	user := svc.ApprovalUser()
	if run == nil && user == "" {
		return nil, nil
	}
	var hints []projectWaitHint
	if run != nil {
		if present, err := projectExecTablePresent(ctx, tx, "router_events"); err != nil {
			return nil, err
		} else if present {
			var id string
			var due int64
			err = tx.QueryRowContext(ctx, `SELECT id,json_extract(payload_json,'$.due') FROM router_events
 WHERE root_id=? AND task_id=? AND run_id=? AND kind='scheduled_check' AND status='pending'
 AND json_valid(payload_json) AND instance_key='project-check:'||json_extract(payload_json,'$.action_id')
 AND json_extract(payload_json,'$.action_id')<>'' AND json_extract(payload_json,'$.cutover_generation')=?
 AND json_type(payload_json,'$.due')='integer' AND json_extract(payload_json,'$.due')>?
 ORDER BY json_extract(payload_json,'$.due') LIMIT 1`, task.RootID, task.ID, run.ID, route.generation, time.Now().Unix()).Scan(&id, &due)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if err == nil && projectHintID(id) {
				hints = append(hints, projectWaitHint{"scheduled_check", id, due})
			}
		}
	}
	if present, err := projectExecTablePresent(ctx, tx, "project_waits"); err != nil || !present {
		return hints, err
	}
	target, err := json.Marshal(projectTaskWakeTarget{Kind: "project_task_wake", ProjectID: main.ProjectID, Generation: route.generation, Revision: main.Revision})
	if err != nil {
		return nil, err
	}
	// A successful consume followed by a lost result must be reconciled.
	// Do not mistake the active turn's own receipt for an earlier unknown.
	if present, err := projectExecTablePresent(ctx, tx, "project_inbox_messages"); err != nil {
		return nil, err
	} else if present {
		var turn string
		if t, ok := ProjectContextTurnFromContext(ctx); ok {
			turn = t.TurnID
		}
		var req string
		err := tx.QueryRowContext(ctx, `SELECT q.claimed_by FROM project_wait_wakeups q
 JOIN project_inbox_messages i ON i.request_id=q.claimed_by AND i.root_id=q.root_id AND i.project_id=q.project_id AND i.session_key=q.session_key
 JOIN tasks t ON t.root_id=q.root_id AND t.id=q.source_id AND t.archived_at='' AND t.status=?
 WHERE q.root_id=? AND q.project_id=? AND q.session_key=? AND q.source_kind='task_change' AND q.source_id=? AND q.target_json=?
 AND (?='' OR q.owner_ref=?)
 AND q.status='claimed' AND i.binding_version=? AND i.state='consumed' AND i.turn_id<>? LIMIT 1`,
			task.Status, task.RootID, main.ProjectID, main.SessionKey, task.ID, string(target), user, "project-task-wake:"+user, main.Revision, turn).Scan(&req)
		if err == nil {
			return nil, errProjectWakeUnconfirmed
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	// Only report a future wait source for a matching Run.
	if run == nil {
		return nil, nil
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT w.wait_id FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id
 WHERE w.root_id=? AND w.project_id=? AND w.session_key=? AND w.task_id='' AND w.owner_ref=? AND w.target_json=?
 AND w.status='waiting' AND w.paused=0 AND c.source_kind='task_change' AND c.condition_id='change' AND c.status='pending' AND c.source_id=? LIMIT 1`,
		task.RootID, main.ProjectID, main.SessionKey, "project-task-wake:"+user, string(target), task.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return hints, nil
	}
	if err != nil {
		return nil, err
	}
	return append(hints, projectWaitHint{"task_change", id, 0}), nil
}

func attachProjectFollowthrough(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, review ProjectDeliveryReview, recovery ProjectAcceptanceRecovery, progress, out map[string]any) {
	if task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		return
	}
	stop, err := projectFollowthroughStop(ctx, store.db, task.ID)
	if err != nil || stop != "" {
		delete(out, "owner_exception")
		if err != nil {
			stop = "stop_state_unavailable"
		}
		out["blocked_reason"], out["next_action"], out["next_step"] = stop, "inspect_task", "verify the stop or pause and require an explicit authorized resume"
		return
	}
	hints, err := projectWaitHints(ctx, svc, store, task, run)
	if errors.Is(err, errProjectWakeUnconfirmed) {
		delete(out, "owner_exception")
		out["next_action"], out["blocked_reason"], out["next_step"] = "inspect_action", "wake_consumed_unconfirmed", "verify the original wake, turn and action receipts in operations before deciding how to proceed. Do not replay"
		return
	}
	if err != nil {
		out["wait_state"] = "unavailable"
	}
	if counts, ok := progress["nodes"].(map[string]int); ok && task.Status == StatusRunning && counts["running"] == 0 && (counts["parked"] > 0 || counts["failed"] > 0 || counts["settled"] == counts["total"]) {
		out["next_action"], out["blocked_reason"], out["next_step"] = "inspect_nodes", "task_projection_pending", "verify node receipts and the active task projection before any new action"
		return
	}
	if run != nil && review.Status == "running" && reviewDisplayState(task.RootID, review) == "review_running" && projectHintID(review.ActionID) {
		hints = append(hints, projectWaitHint{"review", review.ActionID, 0})
	}
	if len(hints) > 0 {
		out["wait_sources"] = hints
	}
	if recovery.State == "owner_block" {
		out["owner_block"] = map[string]string{"action_id": recovery.ActionID, "next_step": "inspect owner_evidence and explicitly replace the decision with current evidence before acceptance"}
	}
	if progress["pending_action"] == true {
		delete(out, "owner_exception")
		var id, kind, status string
		err := store.db.QueryRowContext(ctx, `SELECT id,action_kind,status FROM pending_asks WHERE root_id=? AND task_id=? AND user_id=? AND kind='approval'
 AND user_id<>'' AND action_kind LIKE 'project.%' AND status IN ('pending','approved','executing','execution_unknown')
 ORDER BY status='execution_unknown' DESC, rowid DESC LIMIT 1`, task.RootID, task.ID, svc.ApprovalUser()).Scan(&id, &kind, &status)
		if err == nil && projectHintID(id) && projectHintID(kind) {
			out["pending_action"] = map[string]string{"approval_id": id, "kind": kind, "status": status}
			out["blocked_reason"] = status
			switch status {
			case "execution_unknown":
				out["next_step"] = "inspect the original approval and operations receipt; reconcile only the original action, never replay it"
			case "pending":
				out["next_step"] = "obtain a decision on the existing approval before proceeding"
			default:
				out["next_step"] = "verify execution on the original approval before another action"
			}
		}
		return
	}
	if out["next_action"] == "wait" && len(hints) == 0 {
		out["blocked_reason"], out["next_action"], out["next_step"] = "wake_unverified", "inspect_action", "verify active execution and registration; schedule one check only for a known deadline"
		return
	}
	if run != nil && task.Status == StatusPending && progress["prior_run_active"] != true && out["next_action"] == "inspect_nodes" {
		attachProjectContinuation(ctx, svc, store, task, run, progress, out)
	}
}
