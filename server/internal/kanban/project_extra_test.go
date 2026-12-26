package kanban

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestProjectScheduleApprovalAndMeter(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	next := map[string]any{"at": time.Now().Add(time.Hour).Format(time.RFC3339), "reason": "check artifact"}
	f.request(t, "schedule_check", map[string]any{"at": "2020-01-01T00:00:00Z", "reason": "past"}, false)
	f.request(t, "review", map[string]any{"reviewer": RouterSelection{Agent: "codex", Model: "not-in-catalog", Effort: "high"}}, false)
	ask := f.request(t, "schedule_check", next, true)
	rs := NewRouterStore(f.store.db)
	checks := func() []RouterEvent {
		rows, err := rs.ListEventsByTask(ctx, f.tasks["task-a"])
		if err != nil {
			t.Fatal(err)
		}
		var out []RouterEvent
		for _, r := range rows {
			if r.Kind == RouterEventScheduledCheck {
				out = append(out, r)
			}
		}
		return out
	}
	if len(checks()) != 0 {
		t.Fatal("scheduled before approval")
	}
	f.approve(t, ask)
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, f.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	own := NewProjectOwnership(f.store, f.ref.NodeID, nil)
	if !own.OnlyApprovedTaskActions(ctx, f.ref, state.Binding.OwnerID, "", 0, 1) || own.OnlyApprovedTaskActions(ctx, f.ref, state.Binding.OwnerID, state.TaskID, 0, 1) {
		t.Fatal("schedule must not stale project reads or strip same-task version protection")
	}
	events := checks()
	if len(events) != 1 {
		t.Fatalf("want one check, got %d", len(events))
	}
	if ok, err := rs.ClaimEvent(ctx, events[0].ID, "early"); ok || err != nil {
		t.Fatalf("early claim %v %v", ok, err)
	}
	var row projectTurnUsage
	var raw string
	if err := f.store.db.QueryRow("SELECT usage_json FROM project_turn_usage ORDER BY seq DESC LIMIT 1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row.Turn == "" || row.Calls != 2 || row.Input != nil || row.Output != nil {
		t.Fatalf("bad turn receipt %+v %v", row, err)
	}
}
