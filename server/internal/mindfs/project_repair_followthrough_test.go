package mindfs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectRepairUsesGenerationBoundCorrectionAndKeepsUserAnswer(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "repair-followthrough-task", "repair-followthrough-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	row.Input = map[string]any{}
	row.Input["user_answer"] = "用户明确要求不要改配置"
	row.Input["user_answer_activity_id"] = "real-user-activity"
	input, err := marshalWorkflowJSON(row.Input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET input_json=? WHERE id=?`, input, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeFail, nil, time.Now(), WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	got, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "修复输出校验")
	if err != nil {
		t.Fatal(err)
	}
	if got.Input["project_correction"] != "修复输出校验" || got.Input["project_correction_gen"] != fmt.Sprint(got.ExecutionGen) {
		t.Fatalf("correction is not bound to new generation: %+v", got.Input)
	}
	if got.Input["user_answer"] != "用户明确要求不要改配置" || got.Input["user_answer_activity_id"] != "real-user-activity" {
		t.Fatalf("repair overwrote real user answer: %+v", got.Input)
	}
	prompt := withUserAnswerPrompt(ctx, store, got, "原始任务目标")
	prompt += "\n\n## 工作流原节点计划\n先做旧顺序 B，再做 A。"
	prompt = withWorkflowNodeContext(ctx, store, run, run.Graph.Nodes[0], got, prompt)
	prompt, err = withProjectCorrectionForExecution(ctx, store, got, prompt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "用户明确要求不要改配置") || !strings.Contains(prompt, "修复输出校验") {
		t.Fatalf("prompt lost user boundary or correction: %q", prompt)
	}
	if strings.LastIndex(prompt, "项目负责人本代执行指令") < strings.LastIndex(prompt, "工作流原节点计划") || !strings.Contains(prompt, "对每项结果分别验证") || !strings.Contains(prompt, "旧方案和既往尝试都不构成新的授权") {
		t.Fatalf("current manager instruction did not supersede stale order within the preserved scope: %q", prompt)
	}
}

func TestProjectRepairLegacyMarkerRequiresCurrentGenerationReceipt(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "legacy-repair-task", "legacy-repair-run", agentGraph("worker"))
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	row.ExecutionGen = 4
	row.Input = map[string]any{}
	row.Input["user_answer"] = "legacy approved repair"
	row.Input["user_answer_activity_id"] = routerNodeAnswerPrefix + "project-repair"
	if p := withUserAnswerPrompt(ctx, store, row, "goal"); strings.Contains(p, "legacy approved repair") {
		t.Fatalf("legacy repair was treated as a user answer without durable same-generation evidence: %q", p)
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: WorkflowEventNodeRetried, Payload: map[string]any{"reason": "project_repair", "execution_gen": row.ExecutionGen}, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	p, err := withProjectCorrectionForExecution(ctx, store, row, "goal")
	if err != nil || !strings.Contains(p, "legacy approved repair") {
		t.Fatalf("same-generation legacy repair missing: prompt=%q err=%v", p, err)
	}
	row.ExecutionGen++
	p, err = withProjectCorrectionForExecution(ctx, store, row, "goal")
	if err != nil || strings.Contains(p, "legacy approved repair") {
		t.Fatalf("legacy repair leaked into later generation: prompt=%q err=%v", p, err)
	}
}
