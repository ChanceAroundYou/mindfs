package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func TestProjectToolProgress(t *testing.T) {
	var progress projectToolProgress
	turn := &kanban.ProjectContextTurn{RootID: "r", ProjectID: "p", ContextKey: kanban.ProjectMainContextKey, SessionKey: "s", TurnID: "dialog:m"}
	binding := kanban.ProjectContext{RootID: "r", ProjectID: "p", ContextKey: turn.ContextKey, SessionKey: "s"}
	messages := []kanban.WorkspaceExchange{{ID: "m", State: "consumed"}, {ID: "other", State: "received"}}
	calls := []kanban.RouterToolSpec{{Name: "inspect_task", Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
		got := progress.snapshot(binding, messages)
		if len(got["m"]) != 1 || got["m"][0].Status != "running" {
			t.Fatalf("missing live action: %v", got)
		}
		return "hidden output", nil
	}}}
	handler := progress.instrument(turn, calls)[0].Handler
	out, err := handler(t.Context(), json.RawMessage(`{"input":"hidden argument"}`))
	if err != nil || out != "hidden output" {
		t.Fatal(err)
	}
	got := progress.snapshot(binding, messages)
	raw, _ := json.Marshal(got)
	if len(got) != 1 || got["m"][0].Status != "complete" || strings.Contains(string(raw), "hidden") {
		t.Fatalf("projection: %s", raw)
	}
	binding.RootID = "other"
	if len(progress.snapshot(binding, messages)) != 0 {
		t.Fatal("cross-root leak")
	}
	binding.RootID = "r"
	messages[0].State = "unverified"
	if len(progress.snapshot(binding, messages)) != 0 {
		t.Fatal("unverified message exposed")
	}
}
