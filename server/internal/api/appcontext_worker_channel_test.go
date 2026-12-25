package api

import (
	"mindfs/server/internal/kanban"
	"testing"
)

func TestWorkerChannelFencesOldExecution(t *testing.T) {
	n := kanban.RunflowNode{ID: "n", RunID: "run", SessionKey: "s", ExecutionGen: 1, BindingVersion: 2, Status: kanban.RunflowNodeRunning}
	if !sameWorkerExecution(n, n) {
		t.Fatal("active execution denied")
	}
	for _, change := range []func(*kanban.RunflowNode){
		func(v *kanban.RunflowNode) { v.ExecutionGen++ },
		func(v *kanban.RunflowNode) { v.BindingVersion++ },
		func(v *kanban.RunflowNode) { v.Status = kanban.RunflowNodeCancelled },
		func(v *kanban.RunflowNode) { v.SessionKey = "other" },
		func(v *kanban.RunflowNode) { v.RunID = "other" },
	} {
		m := n
		change(&m)
		if sameWorkerExecution(n, m) {
			t.Fatal("stale worker")
		}
	}
}

func TestWorkflowWorkerFiles(t *testing.T) {
	run := &kanban.Runflow{Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "build", Params: map[string]any{"worker_files": []any{"code/main.go"}}}}}}
	files, err := workflowWorkerFiles(run, "build")
	if err != nil || len(files) != 1 || files[0] != "code/main.go" {
		t.Fatal("write scope lost")
	}
	for _, bad := range []any{nil, ".", []any{}, []any{1}, []any{"../secret"}, []any{".mindfs/key"}} {
		run.Graph.Nodes[0].Params["worker_files"] = bad
		if _, err := workflowWorkerFiles(run, "build"); err == nil {
			t.Fatalf("invalid scope accepted: %v", bad)
		}
	}
}
