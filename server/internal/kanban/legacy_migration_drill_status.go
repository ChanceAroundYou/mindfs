package kanban

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// legacyMigrateTaskStatuses 按计划 16.2 把旧任务状态映射到新状态机。
// 它只改副本库，并保留旧失败原因与诊断；旧 success 若仍有非终态节点会停在
// success 并要求人工复核，绝不自动重启执行。
func legacyMigrateTaskStatuses(ctx context.Context, db *sql.DB, now time.Time) (LegacyMigrationPhaseReport, error) {
	phase := LegacyMigrationPhaseReport{
		Name: legacyMigrationPhaseTask,
		Note: "old task status mapped per plan 16.2; fail->cancelled preserves reason; success is consistency-checked",
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return phase, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
WITH evidence AS (
 SELECT task_id, started_at AS at FROM runflow_nodes WHERE started_at <> ''
 UNION ALL
 SELECT task_id, created_at FROM task_activities WHERE type = 'question' AND created_at <> ''
), first_seen AS (SELECT task_id, MIN(at) AS first_at FROM evidence GROUP BY task_id)
SELECT id, status, result_summary, main_session_key, started_at, aux_session_error, last_error,
       COALESCE(first_at, ''), created_at
FROM tasks LEFT JOIN first_seen ON first_seen.task_id = tasks.id ORDER BY id`)
	if err != nil {
		return phase, err
	}
	type taskRow struct{ id, status, reason, mainSession, startedAt, auxError, lastError, firstAt, createdAt string }
	var tasks []taskRow
	for rows.Next() {
		var task taskRow
		if err := rows.Scan(&task.id, &task.status, &task.reason, &task.mainSession,
			&task.startedAt, &task.auxError, &task.lastError, &task.firstAt, &task.createdAt); err != nil {
			rows.Close()
			return phase, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return phase, err
	}
	rows.Close()

	for _, task := range tasks {
		old := strings.ToLower(strings.TrimSpace(task.status))
		mapped := old
		outcome := "skipped"
		pendingReason := ""
		diagnostics := []string{}
		detail := map[string]any{
			"source":           "tasks.status",
			"mapped_status":    old,
			"pending_reason":   "",
			"main_session_key": task.mainSession,
		}
		switch old {
		case "pending":
			mapped = "pending"
		case "running":
			active, queryErr := legacyTaskProjectedNodeCount(ctx, tx, task.id,
				`status = 'running' AND binding_state = 'bound'`)
			if queryErr != nil {
				return phase, queryErr
			}
			detail["active_node_count"] = active
			if active > 0 {
				mapped = "running"
				detail["mapped_status"] = "running"
			} else {
				mapped = "pending"
				outcome = "migrated"
				pendingReason = "running_without_active_node_runs"
				detail["mapped_status"] = mapped
				detail["pending_reason"] = pendingReason
				diagnostics = append(diagnostics, "legacy running task has no bound active node; not auto-resumed")
			}
		case "paused":
			mapped = "pending"
			outcome = "migrated"
			pendingReason = "legacy_paused"
			detail["mapped_status"] = mapped
			detail["pending_reason"] = pendingReason
		case "waiting_user":
			mapped = "pending"
			outcome = "migrated"
			pendingReason = "legacy_waiting_user"
			detail["mapped_status"] = mapped
			detail["pending_reason"] = pendingReason
		case "success":
			nonTerminal, queryErr := legacyTaskProjectedNodeCount(ctx, tx, task.id,
				`status NOT IN ('success', 'fail', 'skipped', 'cancelled')`)
			if queryErr != nil {
				return phase, queryErr
			}
			detail["non_terminal_node_count"] = nonTerminal
			if nonTerminal > 0 {
				outcome = "manual_review"
				diagnostics = append(diagnostics,
					"legacy success task has non-terminal nodes; kept success without auto-restart")
			}
		case "fail", "failed":
			mapped = "cancelled"
			outcome = "migrated"
			detail["failure_reason"] = task.reason
			detail["mapped_status"] = mapped
		case "cancelled":
			mapped = "cancelled"
		case "canceled":
			mapped = "cancelled"
			outcome = "migrated"
			detail["mapped_status"] = mapped
		default:
			mapped = "pending"
			outcome = "manual_review"
			pendingReason = "legacy_status_unknown"
			detail["mapped_status"] = mapped
			detail["pending_reason"] = pendingReason
			diagnostics = append(diagnostics,
				"unknown legacy task status "+task.status+" mapped to pending for review")
		}
		if len(diagnostics) > 0 {
			detail["diagnostics"] = diagnostics
		}
		mappedLastError := task.lastError
		if strings.TrimSpace(mappedLastError) == "" {
			if strings.TrimSpace(task.auxError) != "" {
				mappedLastError = task.auxError
				detail["last_error_source"] = "aux_session_error"
			} else if (old == "fail" || old == "failed") && strings.TrimSpace(task.reason) != "" {
				mappedLastError = task.reason
				detail["last_error_source"] = "result_summary"
			}
		}
		if strings.TrimSpace(mappedLastError) != "" {
			detail["last_error"] = mappedLastError
		}
		start := task.startedAt
		if start == "" {
			start = task.firstAt
			if start != "" {
				detail["start_source"] = "first_execution_or_question"
			} else {
				switch old {
				case "running", "paused", "waiting_user", "fail", "failed", "success":
					// The legacy status proves execution but not its exact time.
					start = task.createdAt
					detail["start_source"] = "estimated_from_creation"
				}
			}
		}
		detail["started_at"] = start
		if old != mapped || mappedLastError != task.lastError || start != task.startedAt {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, last_error = ?, started_at = ? WHERE id = ?`,
				mapped, mappedLastError, start, task.id); err != nil {
				return phase, err
			}
		}
		if err := upsertLegacyMigrationAudit(ctx, tx, now, legacyMigrationAudit{
			EntityKind: "task", LegacyID: task.id, TargetTable: "tasks", TargetID: task.id,
			LegacyState: task.status, NewState: mapped, Outcome: outcome, Detail: detail,
		}); err != nil {
			return phase, err
		}
		switch outcome {
		case "migrated":
			phase.Migrated++
		case "manual_review":
			phase.ManualReview++
			phase.Note += "; manual review: " + task.id
		default:
			phase.Skipped++
		}
	}
	if err := tx.Commit(); err != nil {
		return phase, err
	}
	return phase, nil
}

func legacyTaskProjectedNodeCount(ctx context.Context, tx *sql.Tx, taskID, predicate string) (int, error) {
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM runflow_nodes WHERE task_id = ? AND `+predicate, taskID).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}
