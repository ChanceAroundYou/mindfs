package mindfs

import (
	"errors"
	"testing"
)

// Close the originating store before reconciling two children of the same
// message. Only one intake was complete when the original session went away.
func TestProjectTaskIntakeSplitCrashRecovery(t *testing.T) {
	f := newLCDialogActionFixture(t, "split-crash", nil)
	ctx := t.Context()
	in := CreateTaskInput{RootID: f.rootID, Name: "same", Input: "原文\n[file: .mindfs/upload/截图.png]"}
	var ids [2]string
	for seq := range ids {
		split := WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: "msg", Sequence: seq, Goal: "shared goal"})
		task, replay, done, err := f.svc.CreateProjectTaskOnce(split, in)
		if err != nil || replay || done || task.Task.ID == "" {
			t.Fatalf("seq %d: replay=%t done=%t err=%v", seq, replay, done, err)
		}
		ids[seq] = task.Task.ID
	}
	if ids[0] == ids[1] {
		t.Fatal("the two children collapsed into one task")
	}
	if err := f.svc.CompleteProjectTaskIntake(ctx, f.rootID, ids[1]); err != nil {
		t.Fatal(err)
	}
	f.rs.Close()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(f.svc.Roots)
	store, err := svc.taskStore(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, seq := range []int{1, 0} {
		split := WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: "msg", Sequence: seq, Goal: "shared goal"})
		task, replay, done, err := svc.CreateProjectTaskOnce(split, in)
		if err != nil || !replay || done != (seq == 1) || task.Task.ID != ids[seq] {
			t.Fatalf("seq %d: task=%s replay=%t done=%t err=%v", seq, task.Task.ID, replay, done, err)
		}
		changed := in
		changed.Input += "edited"
		if _, _, _, err := svc.CreateProjectTaskOnce(split, changed); !errors.Is(err, ErrProjectTaskIntakeConflict) {
			t.Fatalf("seq %d: %v", seq, err)
		}
	}
	var count int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM task_events WHERE type='task_created' AND json_extract(payload_json,'$.project_split.message_id')='msg'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("creation events=%d err=%v", count, err)
	}
}
