package kanban

import (
	"context"
	"time"
)

// Production TaskStores share one database. Only the task's root may inspect,
// recover or deliver its receipt, including receipts written before this guard.
const projectReviewInRoot = `EXISTS (SELECT 1 FROM tasks WHERE id=project_delivery_reviews.task_id AND root_id=?)`

const lostReviewReason = "review outcome unknown after losing contact with reviewer; inspect its session and request a new approved review"

// A missing local owner is not proof of a restart. Allow another process the
// full review budget plus the existing settlement grace. Match the observed
// timestamp so a late sweep cannot overwrite a newer receipt or a final result.
func recoverOrphanReview(ctx context.Context, store *TaskStore, action, updated string) (bool, error) {
	if _, active := runningProjectDeliveryReviews.Load(store.root.ID + "\x00" + action); active {
		return false, nil
	}
	start, err := time.Parse(time.RFC3339Nano, updated)
	now := store.now().UTC()
	if err != nil || now.Sub(start) <= completionVerifierStaleAfter {
		return false, nil
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='unknown',error=?,updated_at=?
 WHERE action_id=? AND status='running' AND updated_at=? AND `+projectReviewInRoot, lostReviewReason, now.Format(time.RFC3339Nano), action, updated, store.root.ID)
	// Even if completion won the race, the caller must refresh its snapshot.
	return true, err
}

func recoverOrphanReviews(ctx context.Context, store *TaskStore) error {
	rows, err := store.db.QueryContext(ctx, `SELECT action_id,updated_at FROM project_delivery_reviews WHERE status='running' AND `+projectReviewInRoot, store.root.ID)
	if err != nil {
		return err
	}
	type candidate struct{ action, updated string }
	var all []candidate
	for rows.Next() {
		var v candidate
		if err := rows.Scan(&v.action, &v.updated); err != nil {
			rows.Close()
			return err
		}
		all = append(all, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, v := range all {
		if _, err := recoverOrphanReview(ctx, store, v.action, v.updated); err != nil {
			return err
		}
	}
	return nil
}

// flushProjectDeliveryReviewNotifications is an outbox: a completed receipt
// remains pending until its deterministic Router event has been persisted.
func (s *Service) flushProjectDeliveryReviewNotifications(ctx context.Context, store *TaskStore) error {
	if err := projectReviewSchema(ctx, store); err != nil {
		return err
	}
	if err := recoverOrphanReviews(ctx, store); err != nil {
		return err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT action_id,task_id,run_id,status,error FROM project_delivery_reviews WHERE status IN ('passed','failed','unknown') AND notified=0 AND `+projectReviewInRoot, store.root.ID)
	if err != nil {
		return err
	}
	type item struct{ action, task, run, status, detail string }
	var all []item
	for rows.Next() {
		var v item
		if err := rows.Scan(&v.action, &v.task, &v.run, &v.status, &v.detail); err != nil {
			rows.Close()
			return err
		}
		all = append(all, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, v := range all {
		_, err := s.AppendWorkerRequestEvent(ctx, store.root.ID, v.task, v.run, "project-review:"+v.action, WorkerRequestPayload{WorkerSessionKey: projectReviewSessionKey(v.action), RequestedAction: "project_review_result", Reason: "Independent review " + v.status + ": " + v.detail, Target: map[string]any{"action_id": v.action, "status": v.status}})
		if err != nil {
			return err
		}
		if _, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET notified=1 WHERE action_id=? AND status=?`, v.action, v.status); err != nil {
			return err
		}
	}
	return nil
}
