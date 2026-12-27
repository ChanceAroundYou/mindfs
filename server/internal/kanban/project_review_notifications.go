package kanban

import (
	"context"
	"time"
)

// The launch registers its owner before INSERT. Scan before draining the outbox,
// so a lost owner never depends on a user opening the review inspector.
func recoverOrphanReviews(ctx context.Context, store *TaskStore) error {
	rows, err := store.db.QueryContext(ctx, "SELECT action_id FROM project_delivery_reviews WHERE status='running'")
	if err != nil {
		return err
	}
	var lost []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if _, active := runningProjectDeliveryReviews.Load(store.root.ID + "\x00" + id); !active {
			lost = append(lost, id)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range lost {
		if _, active := runningProjectDeliveryReviews.Load(store.root.ID + "\x00" + id); active {
			continue
		}
		if _, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='unknown',error=?,updated_at=? WHERE action_id=? AND status='running'`, lostReviewReason, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
			return err
		}
	}
	return nil
}

const lostReviewReason = "review outcome unknown after restart; inspect its session and request a new approved review"

// flushProjectDeliveryReviewNotifications is an outbox: a completed receipt
// remains pending until its deterministic Router event has been persisted.
func (s *Service) flushProjectDeliveryReviewNotifications(ctx context.Context, store *TaskStore) error {
	if err := projectReviewSchema(ctx, store); err != nil {
		return err
	}
	if err := recoverOrphanReviews(ctx, store); err != nil {
		return err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT action_id,task_id,run_id,status,error FROM project_delivery_reviews WHERE status IN ('passed','failed','unknown') AND notified=0`)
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
