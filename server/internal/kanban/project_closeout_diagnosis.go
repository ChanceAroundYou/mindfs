package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// projectCloseoutDiagnosis is a read-only locator, not an authorization or a
// completion preflight. All claims are scoped to the current persisted run.
func projectCloseoutDiagnosis(ctx context.Context, svc *Service, store *TaskStore, card Task, run *Runflow, out map[string]any) error {
	if store == nil || out == nil || card.ID == "" || card.RootID != store.root.ID {
		return ErrRouterReadCrossProject
	}
	actual, err := readAcceptanceTask(ctx, store, card.ID)
	if err != nil || actual.RootID != card.RootID {
		return ErrRouterReadCrossProject
	}
	current, found, err := svc.runflowForTask(ctx, store, card.ID)
	if err != nil {
		return fmt.Errorf("current run unavailable: %w", err)
	}
	if found != (current != nil) || (run == nil) != (current == nil) || run != nil && (run.TaskID != card.ID || current.TaskID != card.ID || run.ID != current.ID) {
		return errors.New("current run mismatch")
	}
	out["task_id"] = card.ID
	out["task_status"] = actual.Status
	out["review"] = map[string]any{"state": "not_checked"}
	out["owner"] = map[string]any{"state": "not_checked"}
	out["effect"] = map[string]any{"state": "not_checked"}
	out["receipt"] = map[string]any{"state": "not_checked"}
	out["classification"] = "not_checked"
	if actual.ArchivedAt != "" || isTerminalStatus(actual.Status) {
		out["state"] = "terminal"
		out["next"] = "inspect task and recorded effects"
	} else {
		out["state"] = "open"
	}
	runID := ""
	if run == nil {
		out["run_state"] = "no_current_run"
		if out["state"] != "terminal" {
			out["next"] = "inspect task execution and original requirements"
		}
	} else {
		runID = run.ID
		out["run_id"] = runID
		out["run_state"] = "current"
	}
	effect := map[string]any{"state": "absent"}
	var effectID, action, kind string
	err = store.db.QueryRowContext(ctx, `SELECT id,COALESCE(json_extract(payload_json,'$.action_id'),''),COALESCE(json_extract(payload_json,'$.kind'),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=? ORDER BY rowid DESC LIMIT 1`, card.ID, runID).Scan(&effectID, &action, &kind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		effect = map[string]any{"state": "recorded", "event_id": effectID, "action_id": action, "kind": diagnosisEnum(kind, "record_acceptance", "complete_task", "disposition", "archive_task", "request_repair")}
	}
	out["effect"] = effect
	var ownerID, ownerAction, outcome string
	err = store.db.QueryRowContext(ctx, `SELECT id,COALESCE(json_extract(payload_json,'$.action_id'),''),COALESCE(json_extract(payload_json,'$.owner_outcome'),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=? AND json_extract(payload_json,'$.owner_outcome') IS NOT NULL ORDER BY rowid DESC LIMIT 1`, card.ID, runID).Scan(&ownerID, &ownerAction, &outcome)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	out["owner"] = map[string]any{"state": "absent"}
	if err == nil {
		out["owner"] = map[string]any{"state": "recorded", "event_id": ownerID, "action_id": ownerAction, "outcome": diagnosisEnum(outcome, "complete", "supplement", "repair", "block")}
	}
	var dispositionID, dispositionAction, dispositionKind string
	err = store.db.QueryRowContext(ctx, `SELECT id,COALESCE(json_extract(payload_json,'$.action_id'),''),COALESCE(json_extract(payload_json,'$.decision.kind'),'') FROM task_events WHERE task_id=? AND type='project_disposition' AND json_extract(payload_json,'$.run_id')=? ORDER BY rowid DESC LIMIT 1`, card.ID, runID).Scan(&dispositionID, &dispositionAction, &dispositionKind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	out["disposition"] = map[string]any{"state": "absent"}
	if err == nil {
		out["disposition"] = map[string]any{"state": "recorded", "event_id": dispositionID, "action_id": dispositionAction, "kind": diagnosisEnum(dispositionKind, "risk", "external_verified", "superseded", "terminated")}
	}
	var exists bool
	if err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='project_delivery_reviews')`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		out["review"] = map[string]any{"state": "not_requested"}
		if out["state"] != "terminal" {
			out["next"] = "inspect original requirements and whether independent review is required"
		}
		return nil
	}
	review, err := scanProjectReview(store.db.QueryRowContext(ctx, `SELECT `+projectReviewCols+` FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1`, card.ID, runID))
	if errors.Is(err, sql.ErrNoRows) {
		out["review"] = map[string]any{"state": "not_requested"}
		if out["state"] != "terminal" {
			out["next"] = "inspect original requirements and whether independent review is required"
		}
		return nil
	}
	if err != nil {
		return err
	}
	state := reviewDisplayState(card.RootID, review)
	reviewSummary := map[string]any{"state": state, "status": diagnosisEnum(review.Status, "running", "unknown", "passed", "failed"), "action_id": review.ActionID}
	if current != nil {
		reviewSummary["run_revision_matches"] = review.RunRevision == current.Revision
		reviewSummary["graph_matches"] = review.GraphHash == current.GraphHash
	}
	out["review"] = reviewSummary
	// Delivery audit compares the persisted event with the exact producer receipt.
	out["receipt"] = map[string]any{"state": "unknown", "source": "audit_unavailable"}
	if review.Status == "running" {
		out["receipt"] = map[string]any{"state": "not_applicable"}
	} else if deliveries, _, err := queryProjectReviewDeliveries(ctx, store, card.ID, 0, review.ActionID); err == nil && len(deliveries) == 1 && deliveries[0].RunID == runID {
		d := deliveries[0]
		out["receipt"] = map[string]any{"state": d.State, "source": d.Source, "event_id": d.EventID, "event_status": d.EventStatus, "event_completed_at": d.EventCompletedAt}
	}
	classification := "unclassified"
	next := "inspect owner evidence, review and recorded effects"
	switch state {
	case "review_running":
		classification, next = "in_progress", "inspect active reviewer and wait for its receipt"
	case "review_unknown":
		classification, next = "unknown", "inspect original reviewer and receipt before retrying"
	case "review_timeout", "review_invalid_output", "review_failed":
		classification, next = "review_failure", "inspect original review and repair the evidence channel"
	case "review_not_passed":
		classification, next = "review_finding", "inspect review findings and distinguish defects from missing evidence"
	case "evidence_missing":
		classification, next = "evidence_missing", "inspect original evidence and review receipt"
	case "review_recorded":
		classification, next = "review_recorded", "inspect owner evidence and completion receipts"
	}
	if err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='project_review_evidence_missing')`).Scan(&exists); err != nil {
		return err
	}
	if exists && review.Status == "failed" {
		var raw string
		err = store.db.QueryRowContext(ctx, `SELECT missing_json FROM project_review_evidence_missing WHERE action_id=? AND task_id=? AND run_id=?`, review.ActionID, card.ID, runID).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			var items []string
			if json.Unmarshal([]byte(raw), &items) != nil || len(items) == 0 {
				return errors.New("invalid evidence missing receipt")
			}
			var consumed bool
			err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND (e.run_id=? AND json_extract(e.payload_json,'$.category')='evidence_missing' OR json_extract(e.payload_json,'$.project_repair_fact')=?))`, card.ID, projectCorrectionFactEvent, runID, "review_missing:"+projectPayloadHash(strings.TrimSpace(raw))).Scan(&consumed)
			if err != nil {
				return err
			}
			out["missing_evidence"] = map[string]any{"source_action_id": review.ActionID, "count": len(items), "consumed": consumed, "availability": "not_checked"}
			classification = "evidence_missing"
			if consumed {
				next = "inspect the previous supplement and its receipt before any retry"
			} else {
				next = "inspect original evidence; verify freshness and prior dispatch before supplementing"
			}
		}
	}
	out["classification"] = classification
	if out["state"] != "terminal" {
		out["next"] = next
	}
	return nil
}

func diagnosisEnum(value string, allowed ...string) string {
	for _, v := range allowed {
		if value == v {
			return v
		}
	}
	return "unknown"
}
