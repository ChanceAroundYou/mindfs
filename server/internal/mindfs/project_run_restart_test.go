package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestProjectNewRunRequiresNewFactAndConsumesIt(t *testing.T) {
	ctx := context.Background()
	store, _, first, _ := newWorkflowCommentFixture(t, "restart-fact-task", "restart-fact-1", agentGraph("worker"))
	first.NodeStates = map[string]string{"worker": RunflowNodeSuccess}
	if err := store.SaveRunflow(ctx, first); err != nil {
		t.Fatal(err)
	}
	pctx := context.WithValue(ctx, projectRunStartFactKey{}, true)
	next := &Runflow{ID: "restart-fact-2", TaskID: first.TaskID, Revision: 1, Graph: agentGraph("renamed-worker")}
	if err := store.CreateRunflowAndSetEngine(pctx, next); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("renamed run: %v", err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM runflows WHERE task_id=?`, first.TaskID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("runs=%d err=%v", count, err)
	}
	earlier := time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `UPDATE runflows SET created_at=? WHERE id=?`, earlier, first.ID); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	brief, err := json.Marshal(map[string]any{"trigger": map[string]any{"user_message": map[string]any{"id": "new-requirement", "body": "New user requirement X", "at": at}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO router_decisions(id,task_id,root_id,trigger_kind,turn_id,brief_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, "restart-user-decision", first.TaskID, store.root.ID, string(RouterTriggerUserMessage), "restart-user-turn", string(brief), "done", at, at)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.CreateRunflowAndSetEngine(pctx, next); err != nil {
		t.Fatal(err)
	}
	next.NodeStates = map[string]string{"renamed-worker": RunflowNodeSuccess}
	if err = store.SaveRunflow(ctx, next); err != nil {
		t.Fatal(err)
	}
	third := &Runflow{ID: "restart-fact-3", TaskID: first.TaskID, Revision: 1, Graph: agentGraph("other")}
	if err = store.CreateRunflowAndSetEngine(pctx, third); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("reused message: %v", err)
	}
}

func TestProjectNewRunAllowsAcceptedStage(t *testing.T) {
	ctx := context.Background()
	store, _, first, _ := newWorkflowCommentFixture(t, "restart-stage-task", "restart-stage-1", agentGraph("worker"))
	first.NodeStates = map[string]string{"worker": RunflowNodeSuccess}
	if err := store.SaveRunflow(ctx, first); err != nil {
		t.Fatal(err)
	}
	ev := TaskEvent{ID: "accepted-stage", TaskID: first.TaskID, Type: "project_effect", Payload: eventPayload(map[string]any{"kind": "record_acceptance", "owner_outcome": "complete", "action_id": "accepted", "run_id": first.ID}), CreatedAt: time.Now().UTC().Add(time.Second)}
	if err := store.AddEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	next := &Runflow{ID: "restart-stage-2", TaskID: first.TaskID, Revision: 1, Graph: agentGraph("next")}
	pctx := context.WithValue(ctx, projectRunStartFactKey{}, true)
	if err := store.CreateRunflowAndSetEngine(pctx, next); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("unverified stage: %v", err)
	}
	if err := store.CreateRunflowAndSetEngine(context.WithValue(pctx, verifiedStageKey{}, "accepted"), next); err != nil {
		t.Fatalf("accepted next stage: %v", err)
	}
}

func TestProjectNewRunAcceptsBoundProjectUserMessage(t *testing.T) {
	ctx := context.Background()
	store, _, first, root := newWorkflowCommentFixture(t, "restart-project-task", "restart-project-run", agentGraph("worker"))
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	first.NodeStates = map[string]string{"worker": RunflowNodeSuccess}
	if err := store.SaveRunflow(ctx, first); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano)
	at := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `UPDATE runflows SET created_at=? WHERE id=?`, before, first.ID); err != nil {
		t.Fatal(err)
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_contexts(project_id,context_key,owner_id,node_id,root_id,root_instance,revision,task_id,session_key,created_at,updated_at) VALUES(?,?,?,?,?,?,1,?,?,?,?)`, "project-a", ProjectTaskContextKey(first.TaskID), "owner", "node", root.ID, "instance", first.TaskID, "session", before, before)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_dialog_messages(id,root_id,project_id,context_key,owner_id,seq,reply_id,body,origin,created_at) VALUES(?,?,?,?,?,1,?,?,?,?)`, "project-user-msg", root.ID, "project-a", ProjectMainContextKey, "owner", "reply", "Please add a new feature", ProjectDialogOriginUser, at)
	if err != nil {
		t.Fatal(err)
	}
	next := &Runflow{ID: "restart-project-next", TaskID: first.TaskID, Revision: 1, Graph: agentGraph("next")}
	pctx := context.WithValue(ctx, projectRunStartFactKey{}, true)
	for _, source := range []string{"workspace", "pilot", "task:sibling"} {
		if _, err := store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET source=?,timeline='task-instruction' WHERE id='project-user-msg'`, source); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateRunflowAndSetEngine(pctx, next); !errors.Is(err, errProjectRepairNoNewFact) {
			t.Fatalf("unrelated %s restarted task: %v", source, err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET source=? WHERE id='project-user-msg'`, "task:"+first.TaskID); err != nil {
		t.Fatal(err)
	}
	if err = store.CreateRunflowAndSetEngine(context.WithValue(ctx, projectRunStartFactKey{}, true), next); err != nil {
		t.Fatalf("project message: %v", err)
	}
}
