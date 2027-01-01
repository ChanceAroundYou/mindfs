package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// ProjectAcceptanceRecovery contains only the identifiers and state needed to
// inspect the original action. It conveys no permission to execute it.
type ProjectAcceptanceRecovery struct {
	State        string `json:"state"`
	TaskID       string `json:"task_id"`
	RunID        string `json:"run_id"`
	ActionID     string `json:"action_id,omitempty"`
	ReviewAbsent bool   `json:"review_absent,omitempty"`
}

func (v ProjectAcceptanceRecovery) ready() bool {
	return v.State == "ready" || v.State == "auto_register"
}

// Reading an ordinary task card also initializes the stall-alert schema.
// Recovery needs only the original task row, even on an older database.
func readAcceptanceTask(ctx context.Context, store *TaskStore, id string) (Task, error) {
	return scanTask(store.db.QueryRowContext(ctx, "SELECT "+taskSelectColumns+" FROM tasks WHERE root_id=? AND id=?", store.root.ID, id))
}

// TaskAcceptanceRecovery is the read-only workbench projection. Do not call
// ProjectDeliveryReviewStatus for a running row here: it settles lost owners.
func (s *Service) TaskAcceptanceRecovery(ctx context.Context, root, id string) *ProjectAcceptanceRecovery {
	store, err := s.taskStore(root)
	if err != nil {
		return nil
	}
	task, err := readAcceptanceTask(ctx, store, id)
	if err != nil || task.RootID != root {
		return nil
	}
	run, current, err := s.runflowForTask(ctx, store, id)
	if err != nil || current != (run != nil) || run != nil && run.TaskID != id {
		return nil
	}
	v := ProjectAcceptanceRecovery{TaskID: id, RunID: runIDOf(run), State: "unavailable"}
	review, err := projectTaskReview(ctx, store, task, run)
	if err != nil {
		return &v
	}
	v, _ = s.acceptanceRecovery(ctx, store, task, run, review)
	if v.State == "" {
		return nil
	}
	return &v
}

func (s *Service) acceptanceRecovery(ctx context.Context, store *TaskStore, task Task, run *Runflow, review ProjectDeliveryReview) (ProjectAcceptanceRecovery, error) {
	// A fresh project has no review ledger yet. Keep this distinct in the
	// read views, but use the same ordinary acceptance checks on Web and
	// Router. A partially missing ledger failed before reaching this point.
	if review.Status == "not_initialized" {
		review.Status = "not_requested"
	}
	v := ProjectAcceptanceRecovery{TaskID: task.ID, RunID: runIDOf(run)}
	switch {
	case task.ArchivedAt != "":
		v.State = "archived"
	case task.Status == StatusCancelled:
		v.State = "cancelled"
	case s.openAcceptanceAction(ctx, store, task, &v):
		// A lost completion receipt takes precedence over the success badge.
	case task.Status == StatusSuccess:
		v.State = "completed"
	default:
		if run != nil {
			prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
			if err != nil {
				v.State = "unavailable"
				return v, err
			}
			if d := prior.decision; d != nil {
				v.ActionID = prior.action
				if d.Outcome != "complete" {
					v.State = "owner_" + d.Outcome
					return v, nil
				}
				_, _, err = checkProjectAcceptance(ctx, s, store, task, run, "complete_task", projectCloseoutArgs{TaskID: task.ID, RunID: run.ID}, review)
				v.State = "ready"
				if err != nil {
					v.State = acceptanceGapState(err)
				}
				return v, err
			}
		}
		v.ActionID = review.ActionID
		v.State = reviewDisplayState(task.RootID, review)
		if review.Status == "not_requested" {
			if run == nil && task.StartedAt == "" {
				return ProjectAcceptanceRecovery{}, nil
			}
			v.State = "review_not_requested"
			v.ReviewAbsent = true
		}
		if review.Status == "passed" || run != nil && (review.Status == "not_requested" || review.Status == "failed" && projectRoutineFailedReviewAllows(review)) {
			stamp, register, gap := checkProjectAcceptance(ctx, s, store, task, run, "complete_task", projectCloseoutArgs{TaskID: task.ID, RunID: v.RunID}, review)
			if gap != nil {
				if review.Status == "passed" || !strings.HasPrefix(gap.Error(), "project closeout: independent review required") {
					v.State = acceptanceGapState(gap)
				}
				return v, gap
			}
			// A non-Git Run with registered evidence can pass the same
			// completion gate without a review. Preserve ReviewAbsent.
			if review.Status == "passed" || strings.Contains(stamp, ":tier-routine:") || (v.ReviewAbsent && stamp != "" && !register) {
				v.State = "ready"
				if register {
					v.State = "auto_register"
				}
			}
		}
	}
	return v, nil
}

// Classify diagnostics only after the authoritative completion gate rejected
// the request. A diagnostic can never enable completion.
func acceptanceGapState(err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, ErrWorkflowTurnActive):
		return "review_running"
	case strings.HasPrefix(msg, "project delivery:"), strings.HasPrefix(msg, "project review: task requirements"), strings.HasPrefix(msg, "project closeout: independent review required"), strings.HasPrefix(msg, "project closeout: current independent direct review required"), strings.HasPrefix(msg, "project closeout: reviewed non-file evidence changed"):
		return "review_stale"
	case strings.HasPrefix(msg, "project closeout: existing evidence outside reviewed scope"), strings.HasPrefix(msg, "project closeout: acceptance files differ"), strings.HasPrefix(msg, "project closeout: artifacts differ"):
		return "scope_conflict"
	case strings.HasPrefix(msg, "project closeout: evidence gate"):
		return "completion_blocked"
	case strings.HasPrefix(msg, "project closeout:"):
		return "evidence_missing"
	default:
		return "unavailable"
	}
}

// Project approval cards do not carry the Run in runflow_id. Recover it from
// the immutable proposal and check the card's action before showing any ID.
func (s *Service) openAcceptanceAction(ctx context.Context, store *TaskStore, task Task, v *ProjectAcceptanceRecovery) bool {
	user := s.ApprovalUser()
	if user == "" {
		return false
	}
	a, err := scanPendingAsk(store.db.QueryRowContext(ctx, `SELECT `+pendingAskColumns+` FROM pending_asks
 WHERE root_id=? AND task_id=? AND user_id=? AND kind='approval'
 AND action_kind IN ('project.disposition','project.complete_task','project.review','project.record_acceptance','project.archive_task')
 AND status IN ('pending','approved','executing','execution_unknown')
 ORDER BY status='execution_unknown' DESC,status='executing' DESC,created_at DESC,id DESC LIMIT 1`, task.RootID, task.ID, user))
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	v.State = "unavailable"
	if err != nil {
		return true
	}
	snap, err := loadProjectActionSnapshot(ctx, store, a.DecisionID)
	var p projectCloseoutProposal
	if err != nil || json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Args.ActionSeq == nil || p.Decision != snap.DecisionID ||
		p.Ref.RootID != task.RootID || p.Args.TaskID != task.ID || p.Args.RunID != v.RunID || "project."+p.Kind != a.ActionKind ||
		a.ActionPayload["action_id"] != p.actionID() || a.DecisionID != ProjectActionIntentRequestID(p.actionID()) ||
		a.ActionPrecondition["snapshot_hash"] != projectPayloadHash(snap.Payload) {
		return true
	}
	v.ActionID = p.actionID()
	switch a.Status {
	case PendingAskStatusPending:
		v.State = "approval_pending"
	case PendingAskStatusApproved, PendingAskStatusExecuting:
		v.State = "action_running"
	case PendingAskStatusExecutionUnknown:
		v.State = "action_unknown"
		if p.Kind == "complete_task" {
			v.State = "completion_unknown"
			r := projectActionResume{svc: s, store: store, ask: a}
			if original, err := r.readCloseout(ctx); err == nil && original.actionID() == v.ActionID && r.verifyCloseoutReceipt(ctx, original) == nil {
				v.State = "completion_applied"
			}
		}
	}
	return true
}

// Classify existing receipts for display only. A failed review can represent
// either a verdict or an execution error. Neither changes the task status.
func reviewDisplayState(root string, r ProjectDeliveryReview) string {
	switch r.Status {
	case "running":
		if _, active := runningProjectDeliveryReviews.Load(root + "\x00" + r.ActionID); active {
			return "review_running"
		}
		return "review_unknown"
	case "unknown":
		return "review_unknown"
	case "passed":
		return "review_recorded"
	case "failed":
		reason := strings.ToLower(strings.TrimSpace(r.Error))
		switch {
		case reason == "review lacks file evidence" || reason == "project review: pass requires findings":
			return "evidence_missing"
		case reason == "review did not pass" || reason == "project review: pass with missing evidence" || len(r.Findings) > 0:
			return "review_not_passed"
		case reason == "project review: expected one json object", reason == "project review: findings must be a string array", reason == "project review: missing must be a string array", strings.HasPrefix(reason, "复核输出不是 json"), strings.Contains(reason, "cannot unmarshal") && strings.Contains(reason, "findings"):
			return "review_invalid_output"
		case strings.Contains(reason, "deadline exceeded"), strings.Contains(reason, "timed out"), strings.Contains(reason, "timeout"), strings.Contains(reason, "超时"):
			return "review_timeout"
		default:
			return "review_failed"
		}
	}
	return "unavailable"
}

// ProjectReviewSummary describes the latest receipt, not completion readiness.
type ProjectReviewSummary struct {
	RunID       string `json:"run_id"`
	State       string `json:"state"`
	reviewState string
}

// ProjectReviewSummaries reads the workspace's pilot rows in one query.
// Do not run Git, initialize optional tables or expose raw diagnostics here.
func (s *TaskStore) ProjectReviewSummaries(ctx context.Context, ids []string) map[string]*ProjectReviewSummary {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.task_id,r.run_id,r.action_id,r.status,r.error,r.findings_json,
 r.run_id<>'' AND NOT EXISTS(SELECT 1 FROM runflows f WHERE f.id=r.run_id AND f.task_id=r.task_id AND f.revision=r.run_revision AND f.graph_hash=r.graph_hash)
 FROM project_delivery_reviews r JOIN (
 SELECT d.task_id,MAX(d.rowid) latest FROM project_delivery_reviews d
 JOIN tasks t ON t.id=d.task_id AND t.root_id=?
 LEFT JOIN task_execution_engines e ON e.task_id=t.id
 WHERE d.task_id IN (SELECT value FROM json_each(?)) AND d.run_id=coalesce(e.runflow_id,'')
 AND (e.engine IS NULL OR e.engine!='workflow' OR e.runflow_id!='')
 GROUP BY d.task_id) current ON r.rowid=current.latest`, s.root.ID, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]*ProjectReviewSummary)
	for rows.Next() {
		var r ProjectDeliveryReview
		var findings string
		var outdated bool
		if rows.Scan(&r.TaskID, &r.RunID, &r.ActionID, &r.Status, &r.Error, &findings, &outdated) != nil || json.Unmarshal([]byte(findings), &r.Findings) != nil {
			return nil
		}
		state := reviewDisplayState(s.root.ID, r)
		if outdated && r.Status != "running" {
			state = "review_stale"
		}
		out[r.TaskID] = &ProjectReviewSummary{RunID: r.RunID, State: state}
	}
	if rows.Err() != nil {
		return nil
	}
	// Show the last applied decision even after a late review. The list never
	// claims precheck readiness. Opening recovery revalidates the full tree.
	decisions, err := s.db.QueryContext(ctx, `SELECT t.id,e.runflow_id,json_extract(v.payload_json,'$.owner_outcome')
 FROM tasks t JOIN task_execution_engines e ON e.task_id=t.id
 JOIN task_events v ON v.rowid=(SELECT MAX(x.rowid) FROM task_events x
 WHERE x.task_id=t.id AND x.type='project_effect' AND json_extract(x.payload_json,'$.run_id')=e.runflow_id
 AND json_extract(x.payload_json,'$.owner_outcome') IS NOT NULL)
 WHERE t.root_id=? AND t.id IN (SELECT value FROM json_each(?)) AND e.engine='workflow'`, s.root.ID, string(raw))
	if err != nil {
		return nil
	}
	defer decisions.Close()
	for decisions.Next() {
		var id, run, outcome string
		if decisions.Scan(&id, &run, &outcome) != nil {
			return nil
		}
		decision := &ProjectReviewSummary{RunID: run, State: "owner_" + outcome}
		if review := out[id]; review != nil && review.RunID == run {
			decision.reviewState = review.State
		}
		out[id] = decision
	}
	if decisions.Err() != nil {
		return nil
	}
	return out
}
