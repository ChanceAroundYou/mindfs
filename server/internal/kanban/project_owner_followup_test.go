package kanban

import "testing"

// A supplement holds completion until the owner actually checks the report.
// A second decision must preserve the original finding and skip another review.
func TestProjectOwnerSupplementThenVerify(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	ctx := t.Context()
	id := f.tasks["task-a"]
	first := f.request(t, "record_acceptance", ownerFields(t, f, "supplement"), true)
	f.approve(t, first)
	f.request(t, "complete_task", map[string]any{"summary": "still waiting"}, false)
	if r := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id); r == nil || r.State != "owner_supplement" {
		t.Fatalf("missing supplement %+v", r)
	}
	fields := ownerFields(t, f, "complete")
	f.approve(t, f.request(t, "record_acceptance", fields, true))
	if r := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id); r == nil || r.State != "ready" || r.ActionID == first.ActionPayload["action_id"] {
		t.Fatalf("missing reassessment %+v", r)
	}
	f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "已复核原报告"}, true))
	task, err := f.store.GetTask(ctx, id)
	if err != nil || task.Status != StatusSuccess {
		t.Fatalf("task=%+v %v", task, err)
	}
}
