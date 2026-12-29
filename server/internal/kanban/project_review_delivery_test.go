package kanban

import (
	"context"
	"testing"
	"time"
)

func seedProjectReviewDelivery(t *testing.T, f *lcCloseoutFixture, action string, notified int, age time.Duration) {
	t.Helper()
	must(t, projectReviewSchema(t.Context(), f.store), "review schema")
	updated := time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
	_, err := f.store.db.ExecContext(t.Context(), `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,error,selection_json,baseline_json,run_revision,graph_hash,notified,updated_at)
VALUES(?,?,?,'failed','review did not pass','{}','{}',1,'graph',?,?)`, action, f.tasks["task-a"], f.runID, notified, updated)
	must(t, err, "seed review delivery")
}

func TestProjectReviewDeliveryAuditRepairsOutboxAndRecentMissingEvent(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	seedProjectReviewDelivery(t, f, "outbox", 0, 0)
	seedProjectReviewDelivery(t, f, "missing-last", 0, time.Minute)
	preexisting := projectReviewWorkerEvent(f.rootID, f.tasks["task-a"], f.runID, "outbox", "failed", "review did not pass")
	if _, inserted, err := NewRouterStore(f.store.db).InsertEvent(ctx, preexisting); err != nil || !inserted {
		t.Fatalf("seed preexisting event: inserted=%v err=%v", inserted, err)
	}
	must(t, f.svc.flushProjectDeliveryReviewNotifications(t.Context(), f.store), "production flush")
	got, err := projectReviewDeliveryAudit(ctx, f.store, f.tasks["task-a"])
	must(t, err, "audit and repair")
	if len(got) != 2 {
		t.Fatalf("deliveries: %+v", got)
	}
	for _, delivery := range got {
		if delivery.State != "persisted" || delivery.Source != "router_events" || !delivery.Notified || delivery.EventID == "" {
			t.Errorf("delivery not persisted: %+v", delivery)
		}
	}
	var count int
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM router_events WHERE root_id=? AND task_id=? AND kind=?`, f.rootID, f.tasks["task-a"], RouterEventWorkerRequest).Scan(&count), "count events")
	if count != 2 {
		t.Fatalf("events=%d, want one event per review", count)
	}
	must(t, f.svc.flushProjectDeliveryReviewNotifications(t.Context(), f.store), "repeat flush")
	got, err = projectReviewDeliveryAudit(ctx, f.store, f.tasks["task-a"])
	must(t, err, "repeat audit")
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM router_events WHERE root_id=? AND task_id=? AND kind=?`, f.rootID, f.tasks["task-a"], RouterEventWorkerRequest).Scan(&count), "recount events")
	if count != 2 || len(got) != 2 {
		t.Fatalf("repeat audit duplicated delivery: count=%d rows=%+v", count, got)
	}
}

func TestProjectReviewDeliveryAuditDoesNotReplayPrunedHistory(t *testing.T) {
	f := newLCCloseout(t)
	seedProjectReviewDelivery(t, f, "old-missing", 1, routerEventRetention+time.Hour)
	must(t, f.svc.flushProjectDeliveryReviewNotifications(t.Context(), f.store), "production flush")
	got, err := projectReviewDeliveryAudit(context.Background(), f.store, f.tasks["task-a"])
	must(t, err, "audit old review")
	if len(got) != 1 || got[0].State != "unknown" || got[0].Source != "router_event_missing_after_retention" || !got[0].Notified {
		t.Fatalf("old missing event must stay unknown: %+v", got)
	}
	var count int
	must(t, f.store.db.QueryRow(`SELECT count(*) FROM router_events WHERE task_id=?`, f.tasks["task-a"]).Scan(&count), "count events")
	if count != 0 {
		t.Fatalf("replayed cleaned history: events=%d", count)
	}
}

func TestProjectReviewDeliveryAuditDoesNotAcceptCrossRootUniqueCollision(t *testing.T) {
	f := newLCCloseout(t)
	action := "cross-root"
	seedProjectReviewDelivery(t, f, action, 0, time.Minute)
	expected := projectReviewWorkerEvent("other-root", f.tasks["task-a"], f.runID, action, "failed", "review did not pass")
	if _, _, err := NewRouterStore(f.store.db).InsertEvent(t.Context(), expected); err != nil {
		t.Fatal(err)
	}
	must(t, f.svc.flushProjectDeliveryReviewNotifications(t.Context(), f.store), "production flush")
	got, err := projectReviewDeliveryAudit(t.Context(), f.store, f.tasks["task-a"])
	must(t, err, "audit collision")
	if len(got) != 1 || got[0].State != "unknown" || got[0].Source != "router_events_conflict" {
		t.Fatalf("cross-root collision trusted: %+v", got)
	}
}
