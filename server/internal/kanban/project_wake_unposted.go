package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Claiming and posting both check the same wake row in their write transaction.
// A superseded item can leave a batch only before its request enters the inbox.
func checkProjectWakeClaim(ctx context.Context, tx *sql.Tx, taskID, wakeID, request string) error {
	var live bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_wait_wakeups
 WHERE wakeup_id=? AND source_id=? AND status='claimed' AND claimed_by=?)`, wakeID, taskID, request).Scan(&live)
	if err != nil {
		return err
	}
	if !live {
		return ErrProjectCutoverTargetMismatch
	}
	return nil
}

func checkProjectWakeDelivery(ctx context.Context, tx *sql.Tx, rows []taskWakeRow, request string) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM project_wait_wakeups WHERE claimed_by=? AND status='claimed'", request).Scan(&count); err != nil {
		return err
	}
	if count != len(rows) {
		return ErrProjectCutoverTargetMismatch
	}
	for _, r := range rows {
		if r.ProjectGeneration != 0 {
			fact, err := projectTaskWakeFact(ctx, tx, r.RootID, r.TaskID, r.RunID, r.ProjectGeneration, r.target.UserID, r.cursor, r.Reason)
			if err != nil {
				return err
			}
			if fact.generation != r.ProjectGeneration || fact.version == "" || fact.version != r.cursor || fact.reason != r.Reason || fact.actor != "" && fact.actor != r.target.UserID {
				return ErrProjectCutoverTargetMismatch
			}
		} else if r.observedAttempt != nil {
			current, err := projectEventRunMatches(ctx, tx, r.TaskID, r.RunID)
			if err != nil {
				return err
			}
			nodes, err := listRunflowNodes(ctx, tx, r.RunID)
			if err != nil {
				return err
			}
			if attempt, _ := taskWakeExecutionIdentity(nodes); !current || attempt != *r.observedAttempt {
				return ErrProjectCutoverTargetMismatch
			}
		}
		if err := checkProjectWakeClaim(ctx, tx, r.TaskID, r.wakeID, request); err != nil {
			return err
		}
	}
	return nil
}

func closeUnpostedWake(ctx context.Context, store *TaskStore, tx *sql.Tx, r *taskWakeRow, now time.Time, rearm, claimed bool) (bool, error) {
	// Inbox and dialog insertion commit together. A surviving message is
	// evidence of delivery even if the inbox record was subsequently lost.
	var posted bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM project_dialog_messages WHERE root_id=? AND client_message_id=?)", store.root.ID, projectTaskEventClientMessageID(r.request)).Scan(&posted)
	if err != nil || posted {
		return true, err
	}
	if !claimed {
		if _, err := loadProjectInboxRow(ctx, tx, r.request); !errors.Is(err, ErrProjectInboxNotFound) {
			return true, err
		}
	} else {
		evidence, err := taskWakeClaimEvidenceJSON(ProjectCutoverSideProject, r.request, TaskWakeClosed, nil)
		if err != nil {
			return true, err
		}
		if err = updateTaskWake(ctx, tx, `UPDATE project_task_cutover_claims SET state='resolved', evidence_json=?,updated_at=?
 WHERE root_id=? AND task_id=? AND effect_id=? AND side='project' AND state='claimed'`, evidence, formatProjectTime(now), store.root.ID, r.TaskID, r.request); err != nil {
			return true, err
		}
	}
	if err := store.settleTaskWakesTx(ctx, tx, []taskWakeRow{*r}, r.request, now, TaskWakeClosed, rearm, ""); err != nil {
		return true, err
	}
	return true, tx.Commit()
}
