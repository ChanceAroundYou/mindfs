package mindfs

import (
	"context"
	"encoding/json"

	"strings"
	"testing"
)

func TestProjectIntakeRecordsExactRequestAndDispatchIntent(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	in := CreateTaskInput{RootID: f.root, Name: "test", Input: "  original\ntext  ", StartImmediately: &start, WorkflowChoice: "specified", WorkflowVersionID: "wf-1", Agent: "codex", Model: "model", Effort: "high"}
	ctx := context.WithValue(f.ctx, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: "message-1", Sequence: 3, Goal: "deliver subset"})
	detail, err := f.svc.CreateProjectTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.e.store.ListEvents(f.ctx, detail.Task.ID)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	var payload struct {
		Input   string           `json:"input"`
		Project bool             `json:"project_intake"`
		Split   ProjectTaskSplit `json:"project_split"`
		Intent  struct {
			Start   *bool  `json:"start_immediately"`
			Choice  string `json:"workflow_choice"`
			Version string `json:"workflow_version_id"`
			Agent   string `json:"agent"`
			Model   string `json:"model"`
			Effort  string `json:"effort"`
		} `json:"dispatch_intent"`
	}
	if err := json.Unmarshal([]byte(events[0].Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Input != in.Input || !payload.Project || payload.Split.MessageID != "message-1" || payload.Split.Sequence != 3 || payload.Split.Goal != "deliver subset" || payload.Intent.Start == nil || *payload.Intent.Start || payload.Intent.Choice != in.WorkflowChoice || payload.Intent.Version != in.WorkflowVersionID || payload.Intent.Agent != in.Agent || payload.Intent.Model != in.Model || payload.Intent.Effort != in.Effort {
		t.Fatalf("payload=%+v", payload)
	}
}

func TestProjectDeferredIntakeKeepsEditableQueuedMessage(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "deferred", Input: "do later", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.e.store.MessageQueue().ListPending(f.ctx, detail.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending messages = %d, want one editable deferred message", len(pending))
	}
	payload, err := decodeTaskMessagePayload(pending[0].PayloadJSON)
	if err != nil || !payload.Deferred {
		t.Fatalf("deferred payload=%+v err=%v", payload, err)
	}
	id := detail.Task.ID
	f.bindTask(id, 1)
	frozen := f.freeze(id, 0)
	owned := f.switchProject(id, frozen.Generation)
	if _, err := f.svc.BindProjectTask(f.ctx, f.root, id, owned.Generation, "operator"); err != nil {
		t.Fatal(err)
	}
	f.sweepOK()
	if msgs := f.messages(); len(msgs) != 0 {
		t.Fatalf("deferred task proposed prematurely: %+v", msgs)
	}
	if _, err := f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool { return len(f.messages()) == 1 })
}

func TestProjectDeferredIntakeCancelledBeforeStart(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "deferred", Input: "do later", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	id := detail.Task.ID
	f.bindTask(id, 1)
	frozen := f.freeze(id, 0)
	owned := f.switchProject(id, frozen.Generation)
	if _, err = f.svc.BindProjectTask(f.ctx, f.root, id, owned.Generation, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.Cancel(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	f.sweepOK()
	if msgs := f.messages(); len(msgs) != 0 {
		t.Fatalf("cancelled task delivered: %+v", msgs)
	}
}

func TestProjectDeferredChangedSelectionStaysQueued(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Input: "later", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.e.store.MessageQueue().ListPending(f.ctx, detail.Task.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("queue=%+v err=%v", rows, err)
	}
	var payload map[string]any
	if err = json.Unmarshal([]byte(rows[0].PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	payload["model"] = "changed"
	data, _ := json.Marshal(payload)
	if _, err = f.e.store.db.ExecContext(f.ctx, `UPDATE message_queue SET payload_json=? WHERE id=?`, string(data), rows[0].ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.e.store.MessageQueue().claimDeferredMessage(f.ctx, rows[0].ID, func(current taskMessagePayload) error {
		return validateDeferredProjectSelection(f.ctx, f.e.store, rows[0], current)
	})
	if err == nil {
		t.Fatal("changed selection was claimed")
	}
	rows, err = f.e.store.MessageQueue().ListPending(f.ctx, detail.Task.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("queue=%+v err=%v", rows, err)
	}
	current, err := decodeTaskMessagePayload(rows[0].PayloadJSON)
	if err != nil || !current.Deferred || current.Model != "changed" {
		t.Fatalf("payload=%+v err=%v", current, err)
	}
}

func TestProjectSpecifiedWorkflowQueuesBeforeHandoffAndRoutesOnce(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := true
	ref := "wf-selected:draft-r7"
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: "chosen", Input: "original request", StartImmediately: &start, WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: ref})
	if err != nil {
		t.Fatal(err)
	}
	id := detail.Task.ID
	rows, err := f.e.store.MessageQueue().ListPending(f.ctx, id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("pending=%+v err=%v", rows, err)
	}
	payload, err := decodeTaskMessagePayload(rows[0].PayloadJSON)
	if err != nil || !payload.Deferred || payload.WorkflowChoice != CommentWorkflowChoiceSpecified || payload.WorkflowVersionID != ref {
		t.Fatalf("payload=%+v err=%v", payload, err)
	}
	if len(f.messages()) != 0 {
		t.Fatal("delivered before handoff")
	}
	f.bindTask(id, 1)
	frozen := f.freeze(id, 0)
	owned := f.switchProject(id, frozen.Generation)
	if _, err = f.svc.BindProjectTask(f.ctx, f.root, id, owned.Generation, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool { return len(f.messages()) == 1 })
	msg := f.messages()[0]
	env, _, err := f.svc.ProjectDialogTurnPrompt(f.ctx, msg)
	must(t, err, "prompt")
	if !strings.Contains(env.CurrentScene, ref) || env.RawInput != "original request" || msg.Body != "original request" {
		t.Fatalf("project message=%q", msg.Body)
	}
}
