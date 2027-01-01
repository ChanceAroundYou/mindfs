package mindfs

import (
	"context"
	"strings"
	"testing"
)

func TestProjectReviewWorkerReport(t *testing.T) {
	task := Task{ID: "task", Name: "task"}
	run := &Runflow{ID: "run", WorkflowID: WorkflowBuiltInID, Graph: BuiltinWorkflowDefinition()}
	origin := projectReviewOrigin{Input: "request", Split: ProjectTaskSplit{Goal: "goal"}}.withTaskEdit(projectTaskEditState{Revision: 1, Goal: "edited"})
	node := RunflowNode{ID: "row", RunID: run.ID, NodeID: "start", ExecutionGen: 1, Status: RunflowNodeSuccess, Output: map[string]any{"summary": "工作已完成"}}
	base := ProjectDeliveryBaseline{Git: true}
	digest := func(rows []RunflowNode) { base.Inputs = projectReviewInputsDigest(task, "latest", origin, rows, nil) }
	rows := []RunflowNode{node}
	digest(rows)
	got, err := projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", rows)
	if err != nil || !strings.Contains(got, "工作已完成") || strings.Contains(got, "verification_report") {
		t.Fatalf("summary only: %q %v", got, err)
	}
	changed := append([]RunflowNode(nil), rows...)
	changed[0].ExecutionGen++
	if _, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", changed); err == nil {
		t.Fatal("changed generation accepted")
	}
	if _, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "changed", rows); err == nil {
		t.Fatal("changed latest accepted")
	}
	node.Output = map[string]any{"summary": "password=abcdefghijklmnop " + strings.Repeat("界", 2000), "verification_report": "test ok"}
	rows = []RunflowNode{node}
	digest(rows)
	got, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", rows)
	if err != nil || strings.Contains(got, "abcdefghijklmnop") || !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, `"truncated":true`) || !strings.Contains(got, `"verification_report"`) {
		t.Fatalf("redaction/truncation: %q %v", got, err)
	}
	node.Output = map[string]any{"summary": "fallback", "unverified": true}
	rows = []RunflowNode{node}
	digest(rows)
	got, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", rows)
	if err != nil || got != "" {
		t.Fatalf("unverified: %q %v", got, err)
	}
	old := node
	old.Output = map[string]any{"summary": "old"}
	node.Status = RunflowNodePending
	rows = []RunflowNode{old, node}
	digest(rows)
	got, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", rows)
	if err != nil || got != "" {
		t.Fatalf("stale success: %q %v", got, err)
	}
	for _, invalid := range []RunflowNode{
		{ID: "row", RunID: "other", NodeID: "start", Status: RunflowNodeSuccess, Output: map[string]any{"summary": "wrong run"}},
		{ID: "row", RunID: "run", NodeID: "other", Status: RunflowNodeSuccess, Output: map[string]any{"summary": "wrong node"}},
		{ID: "row", RunID: "run", NodeID: "start", LoopPath: "loop/1", Status: RunflowNodeSuccess, Output: map[string]any{"summary": "loop"}},
	} {
		rows = []RunflowNode{invalid}
		digest(rows)
		got, err = projectReviewWorkerReportFromNodes(task, run, base, origin, "latest", rows)
		if err != nil || got != "" {
			t.Fatalf("invalid node: %q %v", got, err)
		}
	}
	if !strings.Contains(projectSplitGuidance, "口头工作汇报不自动构成额外报告文件要求") || !strings.Contains(projectSplitGuidance, "用户明确要求随成果提交的报告、核验凭据仍须逐项核对") {
		t.Fatal("split guidance missing boundaries")
	}
	for _, tc := range []struct {
		name string
		run  *Runflow
		base ProjectDeliveryBaseline
	}{
		{"nil run", nil, base}, {"nonfile", run, ProjectDeliveryBaseline{Git: true, Inputs: "x", NonfileDigest: "x"}}, {"no inputs", run, ProjectDeliveryBaseline{Git: true}}, {"not git", run, ProjectDeliveryBaseline{Inputs: "x"}}, {"custom", &Runflow{ID: "run", Graph: BuiltinWorkflowDefinition()}, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectReviewWorkerReport(context.Background(), nil, task, tc.run, tc.base, origin, "latest")
			if err != nil || got != "" {
				t.Fatalf("got %q %v", got, err)
			}
		})
	}
}
