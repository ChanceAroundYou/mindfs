package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// projectReviewDelivery is an owner-visible account of the receipt/outbox and
// its deterministic Router event. State describes persistence, never reading.
type projectReviewDelivery struct {
	ActionID         string `json:"action_id"`
	TaskID           string `json:"task_id"`
	RunID            string `json:"run_id"`
	Status           string `json:"review_status"`
	Detail           string `json:"-"`
	State            string `json:"delivery_state"`
	Source           string `json:"source"`
	EventID          string `json:"event_id,omitempty"`
	EventStatus      string `json:"event_status,omitempty"`
	EventCompletedAt string `json:"event_completed_at,omitempty"`
	Notified         bool   `json:"notified"`
}

const projectReviewDeliveryPageSize = 20

// projectReviewDeliveryAudit preserves the original first-page API.
func projectReviewDeliveryAudit(ctx context.Context, store *TaskStore, taskID string) ([]projectReviewDelivery, error) {
	page, _, err := projectReviewDeliveryPage(ctx, store, taskID, 0)
	return page, err
}

// projectReviewDeliveryPage uses the producer rowid as a stable descending
// cursor, so inserts between requests cannot shift older rows across pages.
// A missing last event is visible even if there is never another notification.
func projectReviewDeliveryPage(ctx context.Context, store *TaskStore, taskID string, before int64) ([]projectReviewDelivery, int64, error) {
	return queryProjectReviewDeliveries(ctx, store, taskID, before, "")
}
func queryProjectReviewDeliveries(ctx context.Context, store *TaskStore, taskID string, before int64, action string) ([]projectReviewDelivery, int64, error) {
	if store == nil || taskID == "" || before < 0 {
		return nil, 0, errors.New("project review delivery audit requires one task")
	}
	query := `SELECT r.rowid,r.action_id,r.task_id,r.run_id,r.status,r.error,r.notified,r.updated_at,
 COALESCE(e.id,''),COALESCE(e.root_id,''),COALESCE(e.task_id,''),COALESCE(e.run_id,''),COALESCE(e.kind,''),COALESCE(e.instance_key,''),COALESCE(e.turn_id,''),COALESCE(e.user_activity_id,''),COALESCE(e.payload_json,''),COALESCE(e.status,''),COALESCE(e.completed_at,'')
 FROM project_delivery_reviews r JOIN tasks t ON t.id=r.task_id AND t.root_id=?
 LEFT JOIN router_events e ON e.unique_key=r.task_id||char(0)||r.run_id||char(0)||?||char(0)||?||r.action_id
	 WHERE r.task_id=? AND r.status IN ('passed','failed','unknown')`
	args := []any{store.root.ID, RouterEventWorkerRequest, RouterEventWorkerRequestInstanceKey("project-review:"), taskID}
	if action != "" {
		query += " AND r.action_id=?"
		args = append(args, action)
	}
	if before > 0 {
		query += ` AND r.rowid < ?`
		args = append(args, before)
	}
	query += ` ORDER BY r.rowid DESC LIMIT ?`
	args = append(args, projectReviewDeliveryPageSize+1)
	rows, err := store.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []projectReviewDelivery{}
	var ids []int64
	for rows.Next() {
		var v projectReviewDelivery
		var event RouterEvent
		var updated string
		var rowid int64
		var eventStatus, eventCompletedAt string
		if err := rows.Scan(&rowid, &v.ActionID, &v.TaskID, &v.RunID, &v.Status, &v.Detail, &v.Notified, &updated, &event.ID, &event.RootID, &event.TaskID, &event.RunID, &event.Kind, &event.InstanceKey, &event.TurnID, &event.UserActivityID, &event.PayloadJSON, &eventStatus, &eventCompletedAt); err != nil {
			return nil, 0, err
		}
		ids = append(ids, rowid)
		expected := projectReviewWorkerEvent(store.root.ID, v.TaskID, v.RunID, v.ActionID, v.Status, v.Detail)
		switch {
		case event.ID != "" && sameProjectReviewEvent(event, expected):
			v.State, v.Source, v.EventID = "persisted", "router_events", event.ID
			v.EventStatus, v.EventCompletedAt = eventStatus, eventCompletedAt
		case event.ID != "":
			v.State, v.Source = "unknown", "router_events_conflict"
		case !v.Notified:
			v.State, v.Source = "undelivered", "outbox"
		default:
			stamp, parseErr := time.Parse(time.RFC3339Nano, updated)
			v.State, v.Source = "unknown", "recent_router_event_missing"
			if parseErr != nil || time.Since(stamp) > routerEventRetention {
				v.Source = "router_event_missing_after_retention"
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) <= projectReviewDeliveryPageSize {
		return out, 0, nil
	}
	return out[:projectReviewDeliveryPageSize], ids[projectReviewDeliveryPageSize-1], nil
}

func projectReviewWorkerEvent(rootID, taskID, runID, action, status, detail string) RouterEvent {
	requestID := "project-review:" + action
	payload, _ := json.Marshal(WorkerRequestPayload{
		WorkerSessionKey: projectReviewSessionKey(action), RequestedAction: "project_review_result",
		Reason: "Independent review " + status + ": " + detail,
		Target: map[string]any{"action_id": action, "status": status},
	})
	instance := RouterEventWorkerRequestInstanceKey(requestID)
	return RouterEvent{
		RootID: rootID, TaskID: taskID, RunID: runID, Kind: RouterEventWorkerRequest,
		InstanceKey: instance, TurnID: routerEventTurnID(requestID, RouterEventWorkerRequest, instance),
		UserActivityID: requestID, PayloadJSON: string(payload),
	}
}

func sameProjectReviewEvent(a, b RouterEvent) bool {
	return a.RootID == b.RootID && a.TaskID == b.TaskID && a.RunID == b.RunID && a.Kind == b.Kind &&
		a.InstanceKey == b.InstanceKey && a.TurnID == b.TurnID && a.UserActivityID == b.UserActivityID && a.PayloadJSON == b.PayloadJSON
}

func persistProjectReviewDelivery(ctx context.Context, svc *Service, store *TaskStore, delivery projectReviewDelivery) (projectReviewDelivery, error) {
	var detail string
	if err := store.db.QueryRowContext(ctx, `SELECT project_delivery_reviews.error FROM project_delivery_reviews JOIN tasks t ON t.id=project_delivery_reviews.task_id AND t.root_id=?
WHERE project_delivery_reviews.action_id=? AND project_delivery_reviews.task_id=? AND project_delivery_reviews.run_id=? AND project_delivery_reviews.status=? AND project_delivery_reviews.status IN ('passed','failed','unknown')`,
		store.root.ID, delivery.ActionID, delivery.TaskID, delivery.RunID, delivery.Status).Scan(&detail); err != nil {
		return projectReviewDelivery{}, err
	}
	expected := projectReviewWorkerEvent(store.root.ID, delivery.TaskID, delivery.RunID, delivery.ActionID, delivery.Status, detail)
	if len(expected.PayloadJSON) > RouterEventMaxPayloadBytes {
		return projectReviewDelivery{}, fmt.Errorf("worker request payload %d bytes exceeds %d", len(expected.PayloadJSON), RouterEventMaxPayloadBytes)
	}
	event, inserted, err := NewRouterStore(store.db).InsertEvent(ctx, expected)
	if err != nil {
		return projectReviewDelivery{}, err
	}
	if !sameProjectReviewEvent(event, expected) {
		return projectReviewDelivery{ActionID: delivery.ActionID, TaskID: delivery.TaskID, RunID: delivery.RunID, Status: delivery.Status, State: "unknown", Source: "router_events_conflict"}, nil
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET notified=1 WHERE action_id=? AND task_id=? AND run_id=? AND status=? AND `+projectReviewInRoot,
		delivery.ActionID, delivery.TaskID, delivery.RunID, delivery.Status, store.root.ID); err != nil {
		return projectReviewDelivery{}, err
	}
	if inserted && svc != nil {
		svc.wakeWorkerRequestRouter(store.root.ID)
	} else if inserted {
		return projectReviewDelivery{}, errors.New("project review delivery service unavailable")
	}
	return projectReviewDelivery{ActionID: delivery.ActionID, TaskID: delivery.TaskID, RunID: delivery.RunID, Status: delivery.Status, State: "persisted", Source: "router_events", EventID: event.ID, Notified: true}, nil
}
