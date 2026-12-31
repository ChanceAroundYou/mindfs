package api

import (
	"mindfs/server/internal/mindfs"
	"testing"
)

func TestWorkerChannelFencesOldExecution(t *testing.T) {
	n := mindfs.RunflowNode{ID: "n", RunID: "run", SessionKey: "s", ExecutionGen: 1, BindingVersion: 2, Status: mindfs.RunflowNodeRunning}
	if !sameWorkerExecution(n, n) {
		t.Fatal("active execution denied")
	}
	for _, change := range []func(*mindfs.RunflowNode){
		func(v *mindfs.RunflowNode) { v.ExecutionGen++ },
		func(v *mindfs.RunflowNode) { v.BindingVersion++ },
		func(v *mindfs.RunflowNode) { v.Status = mindfs.RunflowNodeCancelled },
		func(v *mindfs.RunflowNode) { v.SessionKey = "other" },
		func(v *mindfs.RunflowNode) { v.RunID = "other" },
	} {
		m := n
		change(&m)
		if sameWorkerExecution(n, m) {
			t.Fatal("stale worker")
		}
	}
}

func TestWorkflowWorkerFiles(t *testing.T) {
	run := &mindfs.Runflow{Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Params: map[string]any{"worker_files": []any{"code/main.go"}}}}}}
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
