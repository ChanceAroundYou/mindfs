package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Recreate the approved review input digest under the same SQLite snapshot as
// the correction receipt. A reopen has already cleared the target node after
// comparing it with old; substitute that transaction-verified snapshot.
func projectRepairReviewInputsTx(ctx context.Context, tx *sql.Tx, run *Runflow, old *RunflowNode, defect projectReviewDefect) (string, error) {
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id=?`, run.TaskID))
	if err != nil {
		return "", err
	}
	latest := ""
	messages, err := listRouterUserMessages(ctx, tx, run.TaskID)
	if err != nil {
		return "", err
	}
	if len(messages) > 0 {
		latest = messages[len(messages)-1].Body
	} else {
		rows, err := tx.QueryContext(ctx, `SELECT role,body FROM task_activities WHERE task_id=?`+activityOrderBy, run.TaskID)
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
	var originRaw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='task_created' ORDER BY created_at ASC LIMIT 1`, run.TaskID).Scan(&originRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	origin := parseProjectReviewOrigin(originRaw)
	if present, err := projectExecTablePresent(ctx, tx, "project_task_edit_state"); err != nil {
		return "", err
	} else if present {
		edit, err := projectTaskEditStateFrom(ctx, tx, task.RootID, task.ID)
		if err != nil {
			return "", err
		}
		origin = origin.withTaskEdit(edit)
	}
	if !origin.containsRequirement(latest, defect.Requirement) || defect.RequirementVersion != projectIntakeDigest([]string{origin.Input, latest}) {
		return "", ErrProjectActionSubmitInvalid
	}
	nodes, err := listRunflowNodes(ctx, tx, run.ID)
	if err != nil {
		return "", err
	}
	return projectReviewInputsDigest(task, latest, origin, nodes, old), nil
}
