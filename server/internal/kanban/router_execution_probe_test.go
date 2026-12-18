package kanban

import (
	"context"
	"testing"
	"time"
)

func TestExecutionObservationCarriesLiveStateAndPendingDeliveries(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task := Task{ID: "task-probe", RootID: root.ID, Name: "探针", Status: StatusRunning, MainSessionKey: "sess-probe"}
	if _, err := store.CreateTask(ctx, task, TaskEvent{ID: task.ID + "-created", TaskID: task.ID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO outbox_items(id,task_id,request_id,node_run_id,session_key,message,status,created_at,updated_at)
		 VALUES('ob-1',?,'req-1','','sess-probe','排队留言','queued',?,?)`,
		task.ID, nowUTC().Format(time.RFC3339Nano), nowUTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert outbox: %v", err)
	}
	lastEvent := time.Now().Add(-90 * time.Second)
	svc.SetSessionLiveProbe(func(sessionKey string) (SessionLiveState, bool) {
		if sessionKey != "sess-probe" {
			return SessionLiveState{}, false
		}
		return SessionLiveState{Active: true, EventSeq: 42, LastEventAt: lastEvent}, true
	})

	rs := &RouterService{service: svc, rootID: root.ID}
	brief := &SituationBrief{}
	rs.attachExecutionObservation(ctx, store, task, brief)
	obs := brief.Execution
	if obs == nil {
		t.Fatal("execution observation not attached")
	}
	if !obs.SessionAlive || !obs.Replying || obs.OutputSeq != 42 {
		t.Fatalf("live state = %+v, want alive+replying+seq 42", obs)
	}
	if obs.IdleSeconds < 85 || obs.IdleSeconds > 120 {
		t.Fatalf("idle seconds = %d, want ~90", obs.IdleSeconds)
	}
	if obs.PendingDeliveries != 1 {
		t.Fatalf("pending deliveries = %d, want 1", obs.PendingDeliveries)
	}
	if obs.ObservedAt == "" {
		t.Fatal("observed_at must be set")
	}
}

func TestExecutionObservationWithoutProbeReportsUnknown(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task := Task{ID: "task-probe-offline", RootID: root.ID, Name: "无探针", Status: StatusRunning, MainSessionKey: "sess-offline"}
	if _, err := store.CreateTask(ctx, task, TaskEvent{ID: task.ID + "-created", TaskID: task.ID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	rs := &RouterService{service: svc, rootID: root.ID}
	brief := &SituationBrief{}
	rs.attachExecutionObservation(ctx, store, task, brief)
	if brief.Execution == nil || brief.Execution.SessionAlive || brief.Execution.Replying {
		t.Fatalf("probe-less observation = %+v, want unknown/alive=false", brief.Execution)
	}
}

// 撤回要指得到具体那条留言：探针给的不只是条数，还有行本身。
func TestExecutionProbeCarriesQueuedCommentIDs(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	ctx := context.Background()
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task := Task{ID: "task-probe-queue", RootID: root.ID, Name: "排队", Status: StatusRunning}
	if _, err := store.CreateTask(ctx, task, TaskEvent{ID: task.ID + "-created", TaskID: task.ID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: task.ID, CommentID: "c-1", Author: "user", Role: RoleUser,
		Body: "等等", WorkflowChoice: CommentWorkflowChoiceEmpty,
	}); err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	rs := &RouterService{service: svc, rootID: root.ID}
	brief := &SituationBrief{}
	rs.attachExecutionObservation(ctx, store, task, brief)
	obs := brief.Execution
	if obs == nil {
		t.Fatal("execution observation not attached")
	}
	if obs.PendingDeliveries != 1 {
		t.Fatalf("pending deliveries = %d, want 1", obs.PendingDeliveries)
	}
	if len(obs.PendingComments) != 1 || obs.PendingComments[0].CommentID != "c-1" {
		t.Fatalf("pending comments = %+v, want c-1", obs.PendingComments)
	}
}
