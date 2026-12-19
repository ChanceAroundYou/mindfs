package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type legacyApprovalRow struct {
	ID               string
	UserID           string
	OriginNode       string
	OriginRootID     string
	OriginSession    string
	OriginTaskID     string
	CallerRole       string
	CallerAgent      string
	Reason           string
	TargetNode       string
	TargetRootID     string
	ActionKind       string
	Summary          string
	PayloadJSON      string
	PreconditionJSON string
	DecisionID       string
	Status           string
	DecisionNote     string
	DecidedBy        string
	DecidedAt        string
	ExecutionStatus  int
	ExecutionError   string
	ExecutedAt       string
	ExpiresAt        string
	CreatedAt        string
	UpdatedAt        string
}

func legacyMigratePendingApprovals(
	ctx context.Context,
	taskDB *sql.DB,
	approvalDBPath string,
	now time.Time,
) (LegacyMigrationPhaseReport, LegacyApprovalMigrationCounts, error) {
	phase := LegacyMigrationPhaseReport{
		Name: legacyMigrationPhaseApprovals,
		Note: "only pending action_approvals migrate to pending_asks; ended rows stay in backup; unsupported actions are invalidated",
	}
	var counts LegacyApprovalMigrationCounts
	if strings.TrimSpace(approvalDBPath) == "" {
		phase.Note = "no historical approval DB supplied"
		return phase, counts, nil
	}
	if _, err := os.Stat(approvalDBPath); err != nil {
		return phase, counts, err
	}
	approvalDB, err := sql.Open("sqlite", taskDBDSN(approvalDBPath))
	if err != nil {
		return phase, counts, err
	}
	approvalDB.SetMaxOpenConns(1)
	defer approvalDB.Close()
	if !legacyTableExists(ctx, approvalDB, "action_approvals") {
		return phase, counts, fmt.Errorf("legacy approval DB %s has no action_approvals table", approvalDBPath)
	}
	rows, err := legacyReadApprovalRows(ctx, approvalDB)
	if err != nil {
		return phase, counts, err
	}
	counts.Total = len(rows)
	store := NewPendingAskStore(taskDB)
	store.now = func() time.Time { return now }

	for _, row := range rows {
		if strings.TrimSpace(row.Status) != "pending" {
			counts.EndedSkipped++
			phase.Skipped++
			if err := upsertLegacyMigrationAudit(ctx, taskDB, now, legacyMigrationAudit{
				EntityKind: "action_approval", LegacyID: row.ID,
				TargetTable: "pending_asks", LegacyState: row.Status,
				NewState: "not_migrated", Outcome: "skipped",
				Detail: map[string]any{
					"reason":      "legacy_approval_not_pending",
					"action_kind": row.ActionKind,
				},
			}); err != nil {
				return phase, counts, err
			}
			continue
		}
		counts.Pending++
		decisionID := strings.TrimSpace(row.DecisionID)
		if decisionID == "" {
			decisionID = "legacy-action-approval:" + row.ID
		}
		payload, payloadErr := legacyParseJSONObject(row.PayloadJSON)
		if payloadErr != nil {
			payload = map[string]any{"_legacy_invalid_json": row.PayloadJSON}
		}
		precondition, preconditionErr := legacyParseJSONObject(row.PreconditionJSON)
		if preconditionErr != nil {
			precondition = map[string]any{"_legacy_invalid_json": row.PreconditionJSON}
		}
		expiresAt, hasExpiry, expiryErr := legacyParseOptionalTime(row.ExpiresAt)
		rootID := legacyFirstNonEmpty(row.OriginRootID, row.TargetRootID)
		input := PendingAskCreate{
			ID:                 strings.TrimSpace(row.ID),
			TaskID:             strings.TrimSpace(row.OriginTaskID),
			Source:             PendingAskSourceActionGate,
			Kind:               PendingAskKindApproval,
			SessionKey:         strings.TrimSpace(row.OriginSession),
			ActionTarget:       legacyApprovalTarget(row),
			ActionKind:         strings.TrimSpace(row.ActionKind),
			ActionPayload:      payload,
			ActionPrecondition: precondition,
			ActionSummary:      strings.TrimSpace(row.Summary),
			ActionReason:       strings.TrimSpace(row.Reason),
			UserID:             strings.TrimSpace(row.UserID),
			OriginNode:         strings.TrimSpace(row.OriginNode),
			RootID:             rootID,
			CallerRole:         strings.TrimSpace(row.CallerRole),
			CallerAgent:        strings.TrimSpace(row.CallerAgent),
			DecisionID:         decisionID,
			CreatedAt:          now,
		}
		if hasExpiry {
			expiry := expiresAt.UTC()
			input.ExpiresAt = &expiry
		}
		if parsedCreated, ok := legacyParseTime(row.CreatedAt); ok {
			input.CreatedAt = parsedCreated.UTC()
		}
		if input.ID == "" || input.UserID == "" || input.ActionKind == "" ||
			(input.TaskID == "" && input.SessionKey == "" && input.RootID == "") {
			counts.Unlanded++
			phase.Rejected++
			if err := upsertLegacyMigrationAudit(ctx, taskDB, now, legacyMigrationAudit{
				EntityKind: "action_approval", LegacyID: row.ID,
				TargetTable: "pending_asks", LegacyState: row.Status,
				NewState: "rejected", Outcome: "rejected",
				Detail: map[string]any{
					"reason":      "missing_required_identity_or_owner",
					"action_kind": row.ActionKind,
				},
			}); err != nil {
				return phase, counts, err
			}
			continue
		}
		reasonCode, endOutcome, unsupported := legacyValidateApprovalForMigration(
			row, payload, precondition, payloadErr, preconditionErr,
			hasExpiry, expiresAt, expiryErr, now,
		)
		ask, err := store.CreatePendingAsk(ctx, input)
		if err != nil {
			return phase, counts, fmt.Errorf("create pending ask for legacy approval %s: %w", row.ID, err)
		}
		finalAsk := ask
		if endOutcome != "" && finalAsk.Status == PendingAskStatusPending {
			ended, endErr := store.EndPendingAsk(ctx, finalAsk.ID, PendingAskEnd{
				Outcome:   endOutcome,
				Reason:    reasonCode,
				ActorRole: PendingAskActorController,
			})
			if endErr != nil {
				return phase, counts, fmt.Errorf("end migrated legacy approval %s: %w", row.ID, endErr)
			}
			finalAsk = ended
		}
		detail := map[string]any{
			"decision_id":      decisionID,
			"legacy_decision":  row.DecisionID,
			"action_kind":      row.ActionKind,
			"legacy_status":    row.Status,
			"unsupported":      unsupported,
			"execution_status": row.ExecutionStatus,
		}
		audit := legacyMigrationAudit{
			EntityKind: "action_approval", LegacyID: row.ID,
			TargetTable: "pending_asks", TargetID: finalAsk.ID,
			LegacyState: row.Status, NewState: string(finalAsk.Status),
			Detail: detail,
		}
		if reasonCode == "" {
			counts.OpenPending++
			phase.Migrated++
			audit.Outcome = "migrated"
		} else {
			if endOutcome == PendingAskEndExpired {
				counts.Expired++
			} else {
				counts.Invalidated++
			}
			if unsupported {
				counts.Unsupported++
			}
			phase.Rejected++
			audit.Outcome = "rejected"
			detail["reason"] = reasonCode
		}
		if err := upsertLegacyMigrationAudit(ctx, taskDB, now, audit); err != nil {
			return phase, counts, err
		}
	}
	return phase, counts, nil
}

func legacyReadApprovalRows(ctx context.Context, db *sql.DB) ([]legacyApprovalRow, error) {
	hasDecisionID, err := legacyTableHasColumn(ctx, db, "action_approvals", "decision_id")
	if err != nil {
		return nil, err
	}
	decisionExpr := "''"
	if hasDecisionID {
		decisionExpr = "decision_id"
	}
	query := `SELECT id, user_id, origin_node, origin_root_id, origin_session, origin_task_id,
	caller_role, caller_agent, reason, target_node, target_root_id, action_kind, summary,
	payload_json, precondition_json, ` + decisionExpr + `, status, decision_note, decided_by,
	decided_at, execution_status, execution_error, executed_at, expires_at, created_at, updated_at
	FROM action_approvals ORDER BY id`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyApprovalRow
	for rows.Next() {
		var row legacyApprovalRow
		if err := rows.Scan(
			&row.ID, &row.UserID, &row.OriginNode, &row.OriginRootID, &row.OriginSession, &row.OriginTaskID,
			&row.CallerRole, &row.CallerAgent, &row.Reason, &row.TargetNode, &row.TargetRootID,
			&row.ActionKind, &row.Summary, &row.PayloadJSON, &row.PreconditionJSON, &row.DecisionID,
			&row.Status, &row.DecisionNote, &row.DecidedBy, &row.DecidedAt, &row.ExecutionStatus,
			&row.ExecutionError, &row.ExecutedAt, &row.ExpiresAt, &row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func legacyValidateApprovalForMigration(
	row legacyApprovalRow,
	payload, precondition map[string]any,
	payloadErr, preconditionErr error,
	hasExpiry bool,
	expiresAt time.Time,
	expiryErr error,
	now time.Time,
) (reason string, endOutcome PendingAskEndOutcome, unsupported bool) {
	kind := strings.TrimSpace(row.ActionKind)
	if !legacySupportedApprovalAction(kind) {
		return "unsupported_action_kind", PendingAskEndInvalidated, true
	}
	if payloadErr != nil {
		return "invalid_action_payload_json", PendingAskEndInvalidated, false
	}
	if preconditionErr != nil {
		return "invalid_action_precondition_json", PendingAskEndInvalidated, false
	}
	if expiryErr != nil {
		return "invalid_expires_at", PendingAskEndInvalidated, false
	}
	if reason := legacyValidateApprovalAction(kind, payload, precondition, row); reason != "" {
		return reason, PendingAskEndInvalidated, false
	}
	if hasExpiry && !expiresAt.After(now) {
		return "legacy_approval_expired", PendingAskEndExpired, false
	}
	return "", "", false
}

func legacyValidateApprovalAction(kind string, payload, precondition map[string]any, row legacyApprovalRow) string {
	nodeTarget := legacyFirstNonEmpty(row.TargetNode, row.OriginNode)
	switch kind {
	case "session.delete", "session.maintenance.purge_empty", "session.maintenance.rescue",
		"session.maintenance.restore", "session.archive":
		if legacyPayloadString(payload, "session_key") == "" {
			return "invalid_action_payload"
		}
		if nodeTarget == "" {
			return "invalid_action_target"
		}
	case "task.worktree.teardown", "task.cancel":
		if legacyPayloadString(payload, "task_id") == "" && strings.TrimSpace(row.OriginTaskID) == "" {
			return "invalid_action_payload"
		}
		if nodeTarget == "" {
			return "invalid_action_target"
		}
	case "task.delete":
		if legacyPayloadString(payload, "task_id") == "" {
			return "invalid_action_payload"
		}
		if nodeTarget == "" {
			return "invalid_action_target"
		}
	case "schedule.delete":
		if legacyPayloadString(payload, "schedule_id") == "" {
			return "invalid_action_payload"
		}
		if nodeTarget == "" {
			return "invalid_action_target"
		}
	case "workflow.publish_project", "workflow.publish_global":
		if legacyPayloadString(payload, "workflow_id") == "" {
			return "invalid_action_payload"
		}
		if legacyPayloadString(precondition, "base_draft_revision") == "" {
			return "invalid_action_precondition"
		}
	}
	if len(precondition) == 0 {
		return ""
	}
	hasUpdatedAt, hasBaseRevision := false, false
	for key := range precondition {
		switch key {
		case "updated_at", "workflow_id", "scope", "base_draft_revision":
		default:
			return "invalid_action_precondition"
		}
		if key == "updated_at" {
			hasUpdatedAt = true
		}
		if key == "base_draft_revision" {
			hasBaseRevision = true
		}
	}
	if hasUpdatedAt && hasBaseRevision {
		return "invalid_action_precondition"
	}
	isWorkflowPublish := kind == "workflow.publish_project" || kind == "workflow.publish_global"
	if hasUpdatedAt {
		if legacyPayloadString(precondition, "updated_at") == "" || isWorkflowPublish {
			return "invalid_action_precondition"
		}
		return ""
	}
	if hasBaseRevision {
		if legacyPayloadString(precondition, "base_draft_revision") == "" || !isWorkflowPublish {
			return "invalid_action_precondition"
		}
		if wanted := legacyPayloadString(precondition, "workflow_id"); wanted != "" &&
			wanted != legacyPayloadString(payload, "workflow_id") {
			return "invalid_action_precondition"
		}
		return ""
	}
	return "invalid_action_precondition"
}

func legacySupportedApprovalAction(kind string) bool {
	switch kind {
	case "session.delete",
		"session.maintenance.purge_empty",
		"session.maintenance.rescue",
		"session.maintenance.restore",
		"task.worktree.teardown",
		"task.delete",
		"schedule.delete",
		"session.archive",
		"task.cancel",
		"workflow.publish_project",
		"workflow.publish_global":
		return true
	default:
		return false
	}
}

func legacyApprovalTarget(row legacyApprovalRow) map[string]any {
	target := map[string]any{}
	if taskID := strings.TrimSpace(row.OriginTaskID); taskID != "" {
		target["task_id"] = taskID
	}
	if nodeID := legacyFirstNonEmpty(row.TargetNode, row.OriginNode); nodeID != "" {
		target["node_id"] = strings.TrimSpace(nodeID)
	}
	if rootID := legacyFirstNonEmpty(row.TargetRootID, row.OriginRootID); rootID != "" {
		target["root_id"] = strings.TrimSpace(rootID)
	}
	if sessionKey := strings.TrimSpace(row.OriginSession); sessionKey != "" {
		target["session_key"] = sessionKey
	}
	return target
}

func legacyParseJSONObject(raw string) (map[string]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

func legacyPayloadString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	value, ok := payload[key]
	if !ok {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func legacyParseOptionalTime(raw string) (time.Time, bool, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, false, nil
	}
	parsed, ok := legacyParseTime(raw)
	if !ok {
		return time.Time{}, false, fmt.Errorf("invalid timestamp %q", raw)
	}
	return parsed, true, nil
}
