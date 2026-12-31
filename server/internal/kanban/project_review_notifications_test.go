package kanban

import (
	"strings"
	"testing"
)

func TestProjectReviewOutboxKeepsOtherDeliveries(t *testing.T) {
	f := newLCCloseout(t)
	seedProjectReviewDelivery(t, f, "conflict", 0, 0)
	seedProjectReviewDelivery(t, f, "other", 0, 0)
	_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET error=? WHERE action_id='conflict'`, strings.Repeat("x", RouterEventMaxPayloadBytes))
	must(t, err, "bad review payload")
	for range 2 {
		err = f.svc.flushProjectDeliveryReviewNotifications(t.Context(), f.store)
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("wrong error %v", err)
		}
	}
	var pending, notified, events int
	must(t, f.store.db.QueryRow(`SELECT (SELECT notified FROM project_delivery_reviews WHERE action_id='conflict'),
 (SELECT notified FROM project_delivery_reviews WHERE action_id='other'),
 (SELECT COUNT(*) FROM router_events WHERE user_activity_id='project-review:other')`).Scan(&pending, &notified, &events), "receipt")
	if pending != 0 || notified != 1 || events != 1 {
		t.Fatalf("outbox: bad=%d good=%d events=%d", pending, notified, events)
	}
	// The production outbox starts the coordinator asynchronously. Require
	// its durable inbox receipt before closing the isolated database.
	var event string
	must(t, f.store.db.QueryRow("SELECT id FROM router_events WHERE user_activity_id='project-review:other'").Scan(&event), "event")
	lcWaitCondition(t, "the other review to reach the project inbox", func() bool {
		receipt, err := f.store.ProjectInbox().GetReceipt(t.Context(), "router-event:"+event)
		return err == nil && receipt.State == ProjectInboxReceived
	})
	waitRouterLaneIdle(t, f.rs, f.tasks["task-a"], true)
}
