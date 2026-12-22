package kanban

import (
	"context"
	"testing"
	"time"
)

func TestRouterEventSourcesIndependentFailures(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Now().UTC()
	run := f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodePending, "agent-2": RunflowNodePending})
	f.markOwned(t, "task-1", run.ID, "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	for i, id := range []string{"agent-1", "agent-2"} {
		n := startWorkflowAgentNode(t, f.store, run.ID, id, "session-"+id)
		if err := f.store.FinishRunflowNode(context.Background(), n, RunflowNodeFail, nil, now, WorkflowEventNodeFailed, nil); err != nil {
			t.Fatal(err)
		}
		run.NodeStates[id] = RunflowNodeFail
		if err := f.store.SaveRunflow(context.Background(), run); err != nil {
			t.Fatal(err)
		}
		got := f.scan(t, now.Add(time.Duration(i)*time.Minute)).Produced
		if len(got) != 1 || got[0].Kind != RouterEventRunFailed || got[0].NodeID != id {
			t.Fatalf("%s: want one distinct failure, got %+v", id, got)
		}
		if more := f.scan(t, now.Add(time.Duration(i)*time.Minute+time.Second)).Produced; len(more) != 0 {
			t.Fatal("replayed failure")
		}
	}
}
