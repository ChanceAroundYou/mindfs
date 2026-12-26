package kanban

import (
	"context"
	"testing"
	"time"
)

// 只借用 lcNewExecEnv 的执行方法；数据库、服务和绑定始终来自同一个唤醒现场。
// 重开库后重取视图，避免持有旧连接。
// 暂停后重开库再恢复，也必须使用触发信号中的 Run，而不是等待的空 Run。
func TestLCProjectPilotPausedWakeRun(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	var waitID string
	err := f.e.store.db.QueryRowContext(f.ctx, `SELECT wait_id FROM project_wait_conditions
WHERE source_kind = ? AND source_id = ?`, string(taskWakeSource), lcCutoverTaskID).Scan(&waitID)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.e.store.ProjectWait().PauseWait(f.ctx, waitID); err != nil || !changed {
		t.Fatalf("pause changed=%t err=%v", changed, err)
	}
	_, changed, err := f.e.store.ProjectWait().ApplyObservation(f.ctx, waitID, "change", ProjectWaitObservation{
		SourceKind: taskWakeSource, SourceID: lcCutoverTaskID, ChangeVersion: "pilot-paused-v1",
		RunID: "pilot-original-run", Reason: "review", Status: ProjectWaitObservationSatisfied,
	})
	if err != nil || !changed {
		t.Fatalf("observe changed=%t err=%v", changed, err)
	}
	f.restart()
	if _, changed, err := f.e.store.ProjectWait().ResumeWait(f.ctx, waitID); err != nil || !changed {
		t.Fatalf("resume changed=%t err=%v", changed, err)
	}
	var runID string
	if err := f.e.store.db.QueryRowContext(f.ctx, `SELECT run_id FROM project_wait_wakeups WHERE wait_id = ?`, waitID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if runID != "pilot-original-run" {
		t.Fatalf("wakeup run=%q, want original signal run", runID)
	}
}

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
