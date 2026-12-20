package kanban

import (
	"strings"
	"testing"
)

// Explicit workflow launches are distinct from ordinary comments queued to Router.
func TestExplicitWorkflowLaunchClosesReplyWhileNodeRunning(t *testing.T) {
	f := setupActivityService(t)
	f.wireRunLifecycle(t)
	ctx := t.Context()
	active, _ := f.seedRunState(t, RunflowNodeRunning, RunflowNodeRunning, StatusRunning)
	task, err := f.tasks.GetTask(ctx, active.TaskID)
	if err != nil {
		t.Fatal(err)
	}

	version := WorkflowVersion{WorkflowID: active.WorkflowID, Version: active.Version, Graph: active.Graph}
	reply, err := f.service.beginRunflowVersion(ctx, task, version, "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if reply == nil || reply.Status != ActivityStatusFailed || !strings.Contains(reply.Summary, ErrWorkflowTurnActive.Error()) {
		t.Fatalf("reply = %#v, want failed with active workflow reason", reply)
	}
	persisted, err := f.service.activities.Get(ctx, reply.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != ActivityStatusFailed || persisted.Summary != reply.Summary || persisted.RunID != "" {
		t.Fatalf("persisted reply = %#v, want failed and unbound", persisted)
	}
	runs, err := f.tasks.ListRunflowsForTask(ctx, active.TaskID)
	if err != nil || len(runs) != 1 || runs[0].ID != active.ID || runs[0].NodeStates["agent-1"] != RunflowNodeRunning {
		t.Fatalf("runs = %#v, err = %v; want only original running workflow", runs, err)
	}
}
