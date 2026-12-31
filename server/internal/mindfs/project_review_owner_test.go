package mindfs

import (
	"encoding/json"
	"os/exec"
	"testing"
	"time"
)

// Production TaskStores for different roots open the same mindfs-tasks.db.
// Keep the fixture path (the test DB key) and open a second connection.
func secondReviewRoot(t *testing.T, f *lcCloseoutFixture) (*Service, *TaskStore) {
	t.Helper()
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	other := f.store.root
	other.ID += "-other"
	peer, err := NewTaskStore(other)
	must(t, err, "second root")
	t.Cleanup(func() { _ = peer.Close() })
	foreign := &Service{stores: map[string]*TaskStore{other.ID: peer}}
	foreign.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	return foreign, peer
}

func TestProjectReviewSharedDatabase(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id, dir := t.Context(), f.tasks["task-a"], f.store.root.RootPath
	foreign, peer := secondReviewRoot(t, f)
	for _, args := range [][]string{{"init"}, {"add", "result.txt"}, {"-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "init"}} {
		must(t, exec.Command("git", append([]string{"-C", dir}, args...)...).Run(), "git")
	}
	base, err := CaptureProjectDeliveryBaseline(ctx, dir)
	must(t, err, "baseline")
	sel := RouterSelection{Agent: "codex", Model: "test-luna"}
	const action = "shared-review"
	entered, release := make(chan struct{}), make(chan struct{})
	agent := &codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		_, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`))
		if err != nil {
			t.Error(err)
		}
		close(entered)
		<-release
		return `{"verdict":"pass","findings":["result.txt verified"],"missing":[]}`
	}}
	f.svc.SetRouterAgent(agent)
	start := func() error { return f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, action, sel, base) }
	must(t, start(), "launch")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("review did not read evidence")
	}
	err = foreign.flushProjectDeliveryReviewNotifications(ctx, peer)
	v, inspectErr := foreign.ProjectDeliveryReviewStatus(ctx, peer.root.ID, id, f.runID)
	own, ownErr := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
	replayErr := start()
	close(release)
	for until := time.Now().Add(10 * time.Second); ; {
		if _, live := runningProjectDeliveryReviews.Load(f.rootID + "\x00" + action); !live {
			break
		}
		if time.Now().After(until) {
			t.Fatal("review did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, err, "foreign sweep")
	must(t, inspectErr, "foreign status")
	must(t, ownErr, "own status")
	must(t, replayErr, "replay")
	final, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
	must(t, err, "receipt")
	var events, correct int
	must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*),count(CASE WHEN root_id=? AND run_id=? THEN 1 END) FROM router_events WHERE task_id=? AND user_activity_id=?", f.rootID, f.runID, id, "project-review:"+action).Scan(&events, &correct), "event")
	if v.Status != "not_requested" || own.Status != "running" || final.Status != "passed" || len(final.Findings) != 1 || agent.calls != 1 || events != 1 || correct != 1 {
		t.Fatalf("foreign=%s owner=%s final=%s calls=%d events=%d correct-root=%d", v.Status, own.Status, final.Status, agent.calls, events, correct)
	}

	// Seed the next action without a local goroutine, as seen by another
	// process. Neither replaying the old approval nor the new one can run it.
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at)
 SELECT 'remote',task_id,run_id,'running',selection_json,baseline_json,run_revision,graph_hash,updated_at FROM project_delivery_reviews WHERE action_id=?`, action)
	must(t, err, "remote receipt")
	must(t, start(), "old replay")
	remote := func() error { return f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, "remote", sel, base) }
	must(t, remote(), "remote replay")
	must(t, f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store), "local sweep")
	v, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
	must(t, err, "remote status")
	if v.ActionID != "remote" || v.Status != "running" || len(v.Findings) != 0 || agent.calls != 1 {
		t.Fatalf("remote action=%s status=%s calls=%d", v.ActionID, v.Status, agent.calls)
	}
	_, err = f.store.db.ExecContext(ctx, "UPDATE project_delivery_reviews SET run_revision=run_revision+1 WHERE action_id='remote'")
	must(t, err, "different generation")
	if remote() == nil {
		t.Fatal("reused approval across revisions")
	}
}

func TestProjectReviewRecoveryAndOutboxStayInRoot(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	foreign, peer := secondReviewRoot(t, f)
	must(t, projectReviewSchema(ctx, f.store), "schema")
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	for _, state := range []string{"failed", "running"} {
		_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at)
 VALUES(?,?,?,?,'{}','{}',1,'graph',?)`, "review-"+state, id, f.runID, state, old)
		must(t, err, "seed unnotified receipts")
	}
	must(t, foreign.flushProjectDeliveryReviewNotifications(ctx, peer), "foreign sweep")
	var untouched int
	must(t, peer.db.QueryRowContext(ctx, `SELECT count(*) FROM project_delivery_reviews WHERE task_id=? AND notified=0 AND action_id='review-'||status`, id).Scan(&untouched), "check pending")
	if untouched != 2 {
		t.Fatal("foreign root recovered or delivered another root's receipt")
	}

	// A newer observation between scan and write must win.
	_, err := f.store.db.ExecContext(ctx, "UPDATE project_delivery_reviews SET updated_at=? WHERE action_id='review-running'", time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "refresh")
	_, err = recoverOrphanReview(ctx, f.store, "review-running", old)
	must(t, err, "stale scan")
	must(t, f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store), "owner sweep")
	v, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
	must(t, err, "owner status")
	var events int
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM router_events WHERE root_id=? AND task_id=? AND user_activity_id='project-review:review-failed'`, f.rootID, id).Scan(&events), "owner event")
	if v.Status != "running" || v.ActionID != "review-running" || events != 1 {
		t.Fatalf("latest=%s/%s old events=%d", v.ActionID, v.Status, events)
	}
}
