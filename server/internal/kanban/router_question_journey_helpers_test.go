package kanban

import (
	"context"
	"testing"
)

func countActivityType(activities []*TaskActivity, kind string) int {
	n := 0
	for _, act := range activities {
		if act.Type == kind {
			n++
		}
	}
	return n
}

func mustRun(t *testing.T, store *TaskStore, runID string) *WorkflowRun {
	t.Helper()
	run, err := store.WorkflowRunByID(context.Background(), runID)
	if err != nil {
		t.Fatalf("WorkflowRunByID(%s): %v", runID, err)
	}
	return run
}

func countQuestionJourneyEvents(events []RouterEvent, kind RouterEventKind, runID string) int {
	n := 0
	for _, ev := range events {
		if ev.Kind == kind && ev.RunID == runID {
			n++
		}
	}
	return n
}
