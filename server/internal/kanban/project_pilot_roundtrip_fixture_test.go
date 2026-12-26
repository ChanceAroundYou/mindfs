package kanban

import (
	"context"
	"testing"
	"time"
)

// 只借用 lcNewExecEnv 的执行方法；数据库、服务和绑定始终来自同一个唤醒现场。
// 重开库后重取视图，避免持有旧连接。
func pilotExec(f *lcWakeRouteFixture) *lcExecEnv {
	b := f.e.binding
	return &lcExecEnv{t: f.t, dir: f.e.dir, root: f.e.root, store: f.e.store, svc: f.svc, rootID: f.root, taskID: b.TaskID, ref: b.Ref}
}

func pilotWaitRun(t *testing.T, f *lcWakeRouteFixture, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.WaitRunflowIdle(ctx, f.root, lcCutoverTaskID); err != nil {
		t.Fatal(err)
	}
	run, err := f.e.store.RunflowByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := f.e.store.ListRunflowNodes(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if run.TaskID != lcCutoverTaskID || len(nodes) != 1 || run.RunflowStatus(nodes, false) != NodeSuccess {
		t.Fatalf("run %s task=%s nodes=%+v", id, run.TaskID, nodes)
	}
}

func pilotCheckRunEvidence(t *testing.T, f *lcWakeRouteFixture, req, id string) {
	t.Helper()
	inbox, err := loadProjectInboxRow(f.ctx, f.e.store.db, req)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := parseProjectTaskEventPayload(inbox.payloadJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload.Events) != 1 || payload.Events[0].TaskID != lcCutoverTaskID || payload.Events[0].Reason != "review" {
		t.Fatalf("events=%+v", payload.Events)
	}
	var signal, wake string
	err = f.e.store.db.QueryRowContext(f.ctx, `SELECT s.run_id,w.run_id FROM project_wait_wakeups w
 JOIN project_wait_signals s ON s.wait_id=w.wait_id AND s.change_version=w.change_version
 AND s.source_kind=w.source_kind AND s.source_id=w.source_id
 WHERE w.claimed_by=? AND w.source_id=? AND w.reason='review'`, req, lcCutoverTaskID).Scan(&signal, &wake)
	if err != nil {
		t.Fatal(err)
	}
	if signal != id || payload.Events[0].RunID != id || wake != id {
		t.Errorf("review request=%s: launched=%q signal=%q inbox=%q wakeup=%q", req, id, signal, payload.Events[0].RunID, wake)
	}
}
