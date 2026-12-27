package kanban

import (
	"context"
	"encoding/json"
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
