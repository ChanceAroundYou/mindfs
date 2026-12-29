package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Recreate the approved review input digest under the same SQLite snapshot as
// the correction receipt. A reopen has already cleared the target node after
// comparing it with old; substitute that transaction-verified snapshot.
func projectRepairReviewInputsTx(ctx context.Context, tx *sql.Tx, run *Runflow, old *RunflowNode, requirementVersion *string) (string, error) {
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id=?`, run.TaskID))
	if err != nil {
		return "", err
	}
	latest := ""
	first, found, err := ordinaryUserMessage(ctx, tx, run.TaskID)
	if err != nil {
		return "", err
	}
	hasLatest := found
	if found {
		latest = first.Body
	}
	rows, err := tx.QueryContext(ctx, `SELECT brief_json FROM router_decisions WHERE task_id=? AND trigger_kind=? ORDER BY created_at ASC,id ASC`, run.TaskID, string(RouterTriggerUserMessage))
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return "", err
		}
		var brief routerBriefWithTrigger
		if json.Unmarshal([]byte(raw), &brief) == nil && brief.Trigger.UserMessage != nil && strings.TrimSpace(brief.Trigger.UserMessage.ID) != "" && strings.TrimSpace(brief.Trigger.UserMessage.Body) != "" {
			latest = brief.Trigger.UserMessage.Body
			hasLatest = true
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	if !hasLatest {
		rows, err = tx.QueryContext(ctx, `SELECT role,body FROM task_activities WHERE task_id=?`+activityOrderBy, run.TaskID)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var role, body string
			if err = rows.Scan(&role, &body); err != nil {
				rows.Close()
				return "", err
			}
			if role == RoleUser && strings.TrimSpace(body) != "" {
				latest = body
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
	}
	inputs := []any{task.ID, task.Name, task.WorktreePath, task.WorktreeRootID, latest}
	var originRaw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='task_created' ORDER BY created_at ASC LIMIT 1`, run.TaskID).Scan(&originRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	origin := parseProjectReviewOrigin(originRaw)
	if err == nil && strings.TrimSpace(origin.Split.Goal) != "" {
		inputs = append(inputs, []any{origin.Input, origin.Split})
	}
	*requirementVersion = projectIntakeDigest([]string{origin.Input, latest})
	nodes, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return "", err
	}
	for _, node := range nodes {
		if old != nil && node.ID == old.ID && node.RunID == old.RunID {
			node = *old
		}
		inputs = append(inputs, []any{node.ID, node.ExecutionGen, node.Status, node.Output})
	}
	return projectIntakeDigest(inputs), nil
}
