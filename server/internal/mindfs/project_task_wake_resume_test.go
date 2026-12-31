package mindfs

import (
	"fmt"
	"testing"
	"time"
)

func lcWakeResumableProject(t *testing.T) (*lcWakeRouteFixture, string) {
	t.Helper()
	f := lcNewWakeRouteFixture(t)
	task, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "wake recovery", Input: "work"})
	if err != nil {
		t.Fatal(err)
	}
	id := task.Task.ID
	f.bindTask(id, 1)
	gen := lcControlToProject(t, f, id)
	if _, err = f.svc.ProjectPilotRegister(f.ctx, f.root, id, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	return f, id
}
func lcWakeControl(t *testing.T, f *lcWakeRouteFixture, id, status, event string) {
	t.Helper()
	if _, err := f.e.store.db.ExecContext(f.ctx, `UPDATE tasks SET status=? WHERE id=?`, status, id); err != nil {
		t.Fatal(err)
	}
	if err := f.e.store.AddEvent(f.ctx, TaskEvent{ID: newID("event"), TaskID: id, Type: event, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}
func lcWakeProjectRows(t *testing.T, f *lcWakeRouteFixture, id string) []taskWakeRow {
	t.Helper()
	rows, err := f.e.store.taskWakeRows(f.ctx, "account")
	if err != nil {
		t.Fatal(err)
	}
	var out []taskWakeRow
	for _, r := range rows {
		if r.TaskID == id && r.project != nil {
			out = append(out, r)
		}
	}
	return out
}
func lcWakeProjectCount(t *testing.T, f *lcWakeRouteFixture, id string) int {
	t.Helper()
	var count int
	if err := f.e.store.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM project_waits w JOIN project_wait_conditions c ON c.wait_id=w.wait_id WHERE w.owner_ref='project-task-wake:account' AND c.source_id=?`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
func TestProjectTaskWakeResumePreservesAcknowledgedCursor(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	f.setTaskError(id, "same failure")
	f.sweepOK()
	request := f.requestFor(id)
	if request == "" {
		t.Fatal("missing initial notification")
	}
	f.process(request)
	f.advance(time.Minute)
	f.sweepOK()
	rows := lcWakeProjectRows(t, f, id)
	if len(rows) != 1 || rows[0].cursor == "" {
		t.Fatalf("rearmed subscription=%+v", rows)
	}
	cursor := rows[0].cursor
	lcWakeControl(t, f, id, StatusPending, "task_paused")
	f.sweepOK()
	if rows = lcWakeProjectRows(t, f, id); len(rows) != 0 {
		t.Fatalf("paused subscription still active: %+v", rows)
	}
	count := lcWakeProjectCount(t, f, id)
	f.restart()
	f.sweepOK()
	f.sweepOK()
	if got := lcWakeProjectCount(t, f, id); got != count {
		t.Fatalf("paused repeatedly registered: %d -> %d", count, got)
	}
	lcWakeControl(t, f, id, StatusRunning, "resumed")
	f.sweepOK()
	rows = lcWakeProjectRows(t, f, id)
	if len(rows) != 1 || rows[0].cursor != cursor {
		t.Fatalf("recovered subscription=%+v want cursor=%q", rows, cursor)
	}
	if len(f.messages()) != 1 {
		t.Fatalf("already consumed failure redelivered: %d", len(f.messages()))
	}
	f.setTaskError(id, "new failure")
	f.sweepOK()
	if len(f.messages()) != 2 {
		t.Fatalf("new failure did not wake: %d", len(f.messages()))
	}
}
func TestProjectTaskWakeExplicitCancellationAndTerminal(t *testing.T) {
	t.Run("explicit wait cancellation remains cancelled", func(t *testing.T) {
		f, id := lcWakeResumableProject(t)
		f.sweepOK()
		rows := lcWakeProjectRows(t, f, id)
		if len(rows) != 1 {
			t.Fatalf("subscription=%+v", rows)
		}
		if _, _, err := f.e.store.ProjectWait().CancelWait(f.ctx, rows[0].waitID, "operator cancelled"); err != nil {
			t.Fatal(err)
		}
		lcWakeControl(t, f, id, StatusRunning, "resumed")
		count := lcWakeProjectCount(t, f, id)
		f.restart()
		f.sweepOK()
		f.sweepOK()
		if got := lcWakeProjectCount(t, f, id); got != count {
			t.Fatalf("explicit cancellation overridden: %d -> %d", count, got)
		}
	})
	t.Run("cancelled task stays silent", func(t *testing.T) {
		f, id := lcWakeResumableProject(t)
		f.sweepOK()
		count := lcWakeProjectCount(t, f, id)
		lcWakeControl(t, f, id, StatusCancelled, "cancelled")
		f.sweepOK()
		f.restart()
		f.sweepOK()
		f.sweepOK()
		if got := lcWakeProjectCount(t, f, id); got != count {
			t.Fatalf("cancelled task re-registered: %d -> %d", count, got)
		}
		if len(f.messages()) != 0 {
			t.Fatalf("cancelled task sent wake: %d", len(f.messages()))
		}
	})
	t.Run("terminal delivery remains terminal until reopen", func(t *testing.T) {
		f, id := lcWakeResumableProject(t)
		lcWakeControl(t, f, id, StatusSuccess, "completed")
		f.sweepOK()
		request := f.requestFor(id)
		if request == "" {
			t.Fatal("missing completion notification")
		}
		f.process(request)
		f.advance(time.Minute)
		f.sweepOK()
		count := lcWakeProjectCount(t, f, id)
		f.restart()
		for i := 0; i < 3; i++ {
			f.sweepOK()
		}
		if got := lcWakeProjectCount(t, f, id); got != count {
			t.Fatalf("terminal wake re-registered: %d -> %d", count, got)
		}
		if len(f.messages()) != 1 {
			t.Fatalf("terminal event redelivered: %d", len(f.messages()))
		}
		if err := f.e.store.ReopenTask(f.ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := f.e.store.AddEvent(f.ctx, TaskEvent{ID: newID("event"), TaskID: id, Type: "reopened", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		f.sweepOK()
		if rows := lcWakeProjectRows(t, f, id); len(rows) != 1 {
			t.Fatalf("reopen did not restore observer: %+v", rows)
		}
		f.setTaskError(id, fmt.Sprintf("after reopen %s", id))
		f.sweepOK()
		if len(f.messages()) != 2 {
			t.Fatalf("reopened task did not wake: %d", len(f.messages()))
		}
	})
}
func TestProjectTaskWakeDoesNotReplaceUnsettledClaim(t *testing.T) {
	f, id := lcWakeResumableProject(t)
	f.setTaskError(id, "unprocessed")
	f.sweepOK()
	if f.requestFor(id) == "" {
		t.Fatal("missing initial claim")
	}
	lcWakeControl(t, f, id, StatusPending, "task_paused")
	f.sweepOK()
	count := lcWakeProjectCount(t, f, id)
	lcWakeControl(t, f, id, StatusRunning, "resumed")
	f.sweepOK()
	f.sweepOK()
	if got := lcWakeProjectCount(t, f, id); got != count {
		t.Fatalf("unsettled claim replaced: %d -> %d", count, got)
	}
	if len(f.messages()) != 1 {
		t.Fatalf("unsettled claim duplicated: %d", len(f.messages()))
	}
}
