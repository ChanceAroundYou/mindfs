package kanban

import (
	"context"
	"fmt"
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

func TestProjectReviewDeliveryPageUsesStableRowIDCursor(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	for i := 0; i < 23; i++ {
		seedProjectReviewDelivery(t, f, fmt.Sprintf("page-%02d", i), 0, time.Duration(i)*time.Second)
	}
	first, before, err := projectReviewDeliveryPage(ctx, f.store, f.tasks["task-a"], 0)
	must(t, err, "first delivery page")
	if len(first) != 20 || before == 0 {
		t.Fatalf("first page len=%d before=%d", len(first), before)
	}
	// A newly inserted recent row must not shift the remaining historical rows.
	seedProjectReviewDelivery(t, f, "inserted-between-pages", 0, 0)
	second, next, err := projectReviewDeliveryPage(ctx, f.store, f.tasks["task-a"], before)
	must(t, err, "second delivery page")
	if len(second) != 3 || next != 0 {
		t.Fatalf("second page len=%d next=%d rows=%+v", len(second), next, second)
	}
	seen := map[string]bool{}
	for _, row := range first {
		seen[row.ActionID] = true
	}
	for _, row := range second {
		if seen[row.ActionID] {
			t.Fatalf("row repeated across pages: %q", row.ActionID)
		}
		seen[row.ActionID] = true
	}
	if len(seen) != 23 || seen["inserted-between-pages"] {
		t.Fatalf("historical pages lost/added rows: count=%d inserted=%v", len(seen), seen["inserted-between-pages"])
	}
}

func TestProjectReviewDeliveryPageReturnsEventFieldsOnlyForExactMatch(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	seedProjectReviewDelivery(t, f, "done", 1, 0)
	seedProjectReviewDelivery(t, f, "skipped", 1, 0)
	seedProjectReviewDelivery(t, f, "failed", 1, 0)
	seedProjectReviewDelivery(t, f, "conflict", 1, 0)
	for action, status := range map[string]string{"done": "done", "skipped": "skipped", "failed": "failed"} {
		event := projectReviewWorkerEvent(f.rootID, f.tasks["task-a"], f.runID, action, "failed", "review did not pass")
		if _, _, err := NewRouterStore(f.store.db).InsertEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.db.ExecContext(ctx, `UPDATE router_events SET status=?,completed_at=? WHERE unique_key=?`, status, "2026-12-29T00:00:00Z", RouterEventUniqueKey(event.TaskID, event.RunID, event.Kind, event.InstanceKey)); err != nil {
			t.Fatal(err)
		}
	}
	conflict := projectReviewWorkerEvent(f.rootID, f.tasks["task-a"], f.runID, "conflict", "failed", "different detail")
	if _, _, err := NewRouterStore(f.store.db).InsertEvent(ctx, conflict); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE router_events SET status='done',completed_at=? WHERE unique_key=?`, "2026-12-29T00:00:00Z", RouterEventUniqueKey(conflict.TaskID, conflict.RunID, conflict.Kind, conflict.InstanceKey)); err != nil {
		t.Fatal(err)
	}
	// Pending producer rows are not historical review outcomes.
	if _, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,error,selection_json,baseline_json,run_revision,graph_hash,notified,updated_at) VALUES('pending',?,?,'pending','','{}','{}',1,'graph',0,?)`, f.tasks["task-a"], f.runID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	got, next, err := projectReviewDeliveryPage(ctx, f.store, f.tasks["task-a"], 0)
	must(t, err, "delivery page event statuses")
	if next != 0 || len(got) != 4 {
		t.Fatalf("page len=%d next=%d rows=%+v", len(got), next, got)
	}
	for _, row := range got {
		if row.ActionID == "conflict" {
			if row.State != "unknown" || row.EventStatus != "" || row.EventCompletedAt != "" {
				t.Errorf("conflicting event fields escaped validation: %+v", row)
			}
			continue
		}
		if row.EventStatus == "" || row.EventCompletedAt != "2026-12-29T00:00:00Z" {
			t.Errorf("matching event status/completion absent: %+v", row)
		}
	}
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
