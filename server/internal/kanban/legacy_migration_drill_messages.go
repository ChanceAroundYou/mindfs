package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type legacyContinueRequestRow struct {
	RequestID     string
	TaskID        string
	CommentID     string
	RootID        string
	RunflowNodeID string
	SessionKey    string
	Message       string
	Status        string
	CreatedAt     string
}

type legacyOutboxRow struct {
	ID        string
	RequestID string
	TaskID    string
	Message   string
	Status    string
}

type legacyTaskBrief struct {
	RootID string
	Status string
}

type legacyMessagePlan struct {
	Request      legacyContinueRequestRow
	Queue        *QueuedMessage
	Audit        legacyMigrationAudit
	Outcome      string // migrated | skipped | rejected
	ManualReview bool
}

// legacyAuditWriter 决定迁移结论落在哪张审计表；生产迁移传 nil 表示不留审计，
// 只把有效行搬进 message_queue。
type legacyAuditWriter func(ctx context.Context, ex legacyMigrationExecer, now time.Time, a legacyMigrationAudit) error

func legacyMigrateQueuedMessages(ctx context.Context, db *sql.DB, now time.Time) (LegacyMigrationPhaseReport, error) {
	return legacyMigrateQueuedMessagesTo(ctx, db, now, upsertLegacyMigrationAudit)
}

// legacyMigrateQueuedMessagesTo 是 messages 阶段的实现：分类规则与审计落点分开，
// 让生产迁移复用同一套分类而不必建 legacy_migration_map。
func legacyMigrateQueuedMessagesTo(ctx context.Context, db *sql.DB, now time.Time, write legacyAuditWriter) (LegacyMigrationPhaseReport, error) {
	phase := LegacyMigrationPhaseReport{
		Name: legacyMigrationPhaseMessages,
		Note: "valid pending legacy messages -> message_queue; consumed/uncertain history not auto-resent",
	}
	requests, err := legacyReadContinueRequests(ctx, db)
	if err != nil {
		return phase, err
	}
	outboxes, err := legacyReadOutboxItems(ctx, db)
	if err != nil {
		return phase, err
	}
	tasks, err := legacyReadTaskBriefs(ctx, db)
	if err != nil {
		return phase, err
	}
	outboxByRequest := map[string][]legacyOutboxRow{}
	for _, item := range outboxes {
		outboxByRequest[item.RequestID] = append(outboxByRequest[item.RequestID], item)
	}
	knownRequests := map[string]bool{}
	plans := make([]legacyMessagePlan, 0, len(requests))
	for _, req := range requests {
		knownRequests[req.RequestID] = true
		plan, err := legacyPlanQueuedMessage(ctx, db, req, outboxByRequest[req.RequestID], tasks, now)
		if err != nil {
			return phase, err
		}
		plans = append(plans, plan)
	}
	for _, item := range outboxes {
		if knownRequests[item.RequestID] {
			continue
		}
		plans = append(plans, legacyMessagePlan{
			Request: legacyContinueRequestRow{RequestID: item.RequestID, TaskID: item.TaskID, CommentID: item.ID},
			Outcome: "rejected",
			Audit: legacyMigrationAudit{
				EntityKind: "legacy_outbox_item", LegacyID: item.TaskID + "/" + item.ID,
				TargetTable: "message_queue", LegacyState: item.Status,
				NewState: "rejected", Outcome: "rejected",
				Detail: map[string]any{
					"request_id": item.RequestID,
					"reason":     "orphan_outbox_item",
				},
			},
		})
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return phase, err
	}
	defer tx.Rollback()
	baseQueue := NewMessageQueueStore(db)
	baseQueue.now = func() time.Time { return now }
	queue := baseQueue.WithTx(tx)
	for i := range plans {
		plan := &plans[i]
		switch plan.Outcome {
		case "migrated":
			queued, _, enqueueErr := queue.Enqueue(ctx, *plan.Queue)
			if errors.Is(enqueueErr, ErrQueuedMessageConflict) {
				plan.Outcome = "rejected"
				plan.Audit.Outcome = "rejected"
				plan.Audit.NewState = "rejected"
				plan.Audit.Detail["reason"] = "idempotency_key_conflict"
				if err := writeLegacyAudit(ctx, write, tx, now, plan.Audit); err != nil {
					return phase, err
				}
				phase.Rejected++
				continue
			}
			if enqueueErr != nil {
				return phase, enqueueErr
			}
			plan.Audit.TargetID = queued.ID
			plan.Audit.Detail["result_id"] = queued.ID
			plan.Audit.Detail["target_kind"] = queued.TargetKind
			if err := writeLegacyAudit(ctx, write, tx, now, plan.Audit); err != nil {
				return phase, err
			}
			phase.Migrated++
		case "skipped":
			if err := writeLegacyAudit(ctx, write, tx, now, plan.Audit); err != nil {
				return phase, err
			}
			phase.Skipped++
		default:
			if err := writeLegacyAudit(ctx, write, tx, now, plan.Audit); err != nil {
				return phase, err
			}
			phase.Rejected++
			if plan.ManualReview {
				phase.ManualReview++
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return phase, err
	}
	return phase, nil
}

func legacyPlanQueuedMessage(
	ctx context.Context,
	db *sql.DB,
	req legacyContinueRequestRow,
	outboxes []legacyOutboxRow,
	tasks map[string]legacyTaskBrief,
	now time.Time,
) (legacyMessagePlan, error) {
	plan := legacyMessagePlan{Request: req}
	statuses := make([]string, 0, 1+len(outboxes))
	sources := make([]string, 0, 1+len(outboxes))
	if strings.TrimSpace(req.Status) != "" {
		statuses = append(statuses, req.Status)
		sources = append(sources, "continue_requests")
	}
	for _, item := range outboxes {
		if strings.TrimSpace(item.Status) != "" {
			statuses = append(statuses, item.Status)
		}
		sources = append(sources, "outbox_items")
	}
	auditKey := req.TaskID + "/" + req.CommentID
	baseDetail := func(reason string) map[string]any {
		detail := map[string]any{
			"request_id":      req.RequestID,
			"comment_id":      req.CommentID,
			"legacy_statuses": statuses,
			"sources":         sources,
		}
		if reason != "" {
			detail["reason"] = reason
		}
		return detail
	}
	reject := func(reason, newState string, manual bool) legacyMessagePlan {
		plan.Outcome = "rejected"
		plan.ManualReview = manual
		plan.Audit = legacyMigrationAudit{
			EntityKind: "legacy_message", LegacyID: auditKey,
			TargetTable: "message_queue", LegacyState: strings.Join(statuses, "/"),
			NewState: newState, Outcome: "rejected", Detail: baseDetail(reason),
		}
		return plan
	}
	skip := func(reason, newState string) legacyMessagePlan {
		plan.Outcome = "skipped"
		plan.Audit = legacyMigrationAudit{
			EntityKind: "legacy_message", LegacyID: auditKey,
			TargetTable: "message_queue", LegacyState: strings.Join(statuses, "/"),
			NewState: newState, Outcome: "skipped", Detail: baseDetail(reason),
		}
		return plan
	}

	if strings.TrimSpace(req.CommentID) == "" {
		return reject("missing_comment_id", "rejected", false), nil
	}
	task, ok := tasks[req.TaskID]
	if !ok {
		return reject("missing_task", "rejected", false), nil
	}
	switch legacyCombineDeliveryClass(statuses) {
	case "consumed":
		return skip("already_consumed", "not_requeued"), nil
	case "inactive":
		return skip("delivery_terminal", "not_requeued"), nil
	case "uncertain":
		return reject("delivery_state_uncertain", "manual_review", true), nil
	}
	if isTerminalStatus(task.Status) {
		return skip("task_terminal", "not_requeued"), nil
	}

	var targetKind, runflowID, nodeID, targetSession, idempotencyKey string
	if strings.TrimSpace(req.RunflowNodeID) != "" {
		runID, node, sessionKey, found, err := legacyLookupRunflowNodeTarget(ctx, db, req.RunflowNodeID)
		if err != nil {
			return plan, err
		}
		if !found {
			return reject("unresolved_node_run_target", "rejected", false), nil
		}
		targetKind = MessageTargetNode
		runflowID = runID
		nodeID = node
		targetSession = legacyFirstNonEmpty(req.SessionKey, sessionKey)
		if targetSession == "" {
			return reject("missing_target_session", "rejected", false), nil
		}
		idempotencyKey = "node:" + req.CommentID
	} else {
		targetKind = MessageTargetRouter
		idempotencyKey = "comment:" + req.CommentID
	}

	body := legacyFirstNonEmpty(req.Message)
	for _, item := range outboxes {
		body = legacyFirstNonEmpty(body, item.Message)
	}
	if body == "" {
		activityBody, err := legacyLookupActivityBody(ctx, db, req.TaskID, req.CommentID)
		if err != nil {
			return plan, err
		}
		body = legacyFirstNonEmpty(activityBody)
	}
	if body == "" {
		return reject("missing_message_body", "rejected", false), nil
	}
	rootID := legacyFirstNonEmpty(req.RootID, task.RootID)
	if rootID == "" {
		return reject("missing_root_id", "rejected", false), nil
	}
	createdAt := now
	if parsed, ok := legacyParseTime(req.CreatedAt); ok {
		createdAt = parsed.UTC()
	}
	msg := QueuedMessage{
		ID:               "legacy-qmsg:" + req.TaskID + ":" + req.CommentID,
		RootID:           rootID,
		TaskID:           req.TaskID,
		RunflowID:        runflowID,
		TargetKind:       targetKind,
		NodeID:           nodeID,
		TargetSessionKey: targetSession,
		BindingVersion:   0,
		Body:             body,
		IdempotencyKey:   idempotencyKey,
		CreatedAt:        createdAt,
	}
	detail := baseDetail("")
	detail["target_kind"] = targetKind
	detail["runflow_id"] = runflowID
	detail["node_id"] = nodeID
	detail["idempotency_key"] = idempotencyKey
	detail["node_run_id"] = req.RunflowNodeID
	detail["session_key"] = targetSession
	plan.Outcome = "migrated"
	plan.Queue = &msg
	plan.Audit = legacyMigrationAudit{
		EntityKind: "legacy_message", LegacyID: auditKey,
		TargetTable: "message_queue", LegacyState: strings.Join(statuses, "/"),
		NewState: "queued", Outcome: "migrated", Detail: detail,
	}
	return plan, nil
}

func legacyReadContinueRequests(ctx context.Context, db *sql.DB) ([]legacyContinueRequestRow, error) {
	rows, err := db.QueryContext(ctx, `
SELECT request_id, task_id, comment_id, root_id, node_run_id, session_key, message, status, created_at
FROM continue_requests
ORDER BY task_id, request_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyContinueRequestRow
	for rows.Next() {
		var r legacyContinueRequestRow
		if err := rows.Scan(&r.RequestID, &r.TaskID, &r.CommentID, &r.RootID,
			&r.RunflowNodeID, &r.SessionKey, &r.Message, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func legacyReadOutboxItems(ctx context.Context, db *sql.DB) ([]legacyOutboxRow, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, request_id, task_id, message, status
FROM outbox_items
ORDER BY task_id, request_id, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyOutboxRow
	for rows.Next() {
		var item legacyOutboxRow
		if err := rows.Scan(&item.ID, &item.RequestID, &item.TaskID, &item.Message, &item.Status); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func legacyReadTaskBriefs(ctx context.Context, db *sql.DB) (map[string]legacyTaskBrief, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, root_id, status FROM tasks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]legacyTaskBrief{}
	for rows.Next() {
		var id string
		var brief legacyTaskBrief
		if err := rows.Scan(&id, &brief.RootID, &brief.Status); err != nil {
			return nil, err
		}
		out[id] = brief
	}
	return out, rows.Err()
}

func legacyLookupRunflowNodeTarget(ctx context.Context, db *sql.DB, runflowNodeID string) (runID, nodeID, sessionKey string, found bool, err error) {
	err = db.QueryRowContext(ctx, `
SELECT run_id, node_id, session_key FROM workflow_node_runs WHERE id = ? LIMIT 1`,
		strings.TrimSpace(runflowNodeID)).Scan(&runID, &nodeID, &sessionKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, fmt.Errorf("lookup legacy node run %q: %w", runflowNodeID, err)
	}
	return runID, nodeID, sessionKey, true, nil
}

func legacyLookupActivityBody(ctx context.Context, db *sql.DB, taskID, activityID string) (string, error) {
	var body string
	err := db.QueryRowContext(ctx, `
SELECT body FROM task_activities WHERE task_id = ? AND id = ? LIMIT 1`,
		taskID, activityID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return body, nil
}

func legacyCombineDeliveryClass(statuses []string) string {
	best, bestRank := "pending", 0
	ranks := map[string]int{"pending": 0, "inactive": 1, "uncertain": 2, "consumed": 3}
	for _, status := range statuses {
		class := legacyDeliveryClass(status)
		if ranks[class] > bestRank {
			best, bestRank = class, ranks[class]
		}
	}
	return best
}

func legacyDeliveryClass(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "queued", "recorded":
		return "pending"
	case "consumed", "steer_confirmed":
		return "consumed"
	case "blocked", "needs_user", "delivery_failed", "withdrawn", "cancelled", "canceled", "failed":
		return "inactive"
	default:
		// unknown / delivery_pending / steer_sent / steer_pending 等无法确认是否已送达：
		// 宁可人工核对，也不自动重发。
		return "uncertain"
	}
}

func legacyFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func legacyParseTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// writeLegacyAudit 在审计写入方为 nil 时跳过落表。
func writeLegacyAudit(ctx context.Context, write legacyAuditWriter, ex legacyMigrationExecer, now time.Time, a legacyMigrationAudit) error {
	if write == nil {
		return nil
	}
	return write(ctx, ex, now, a)
}
