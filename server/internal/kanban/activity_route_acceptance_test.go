package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 直连任务没有 WorkflowRun 是合法状态：record_acceptance 应把验收项写进空
// run_id 命名空间，而不是把「没有 Run」当成存储错误。
func TestApplyRouteRecordAcceptanceAllowsDirectTaskWithoutRun(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	action := RouterAction{
		Seq:  0,
		Kind: RouterActionRecordAcceptance,
		Items: []AcceptanceItemInput{
			{Text: "直连回复落库", EvidenceClass: AcceptanceSelfReport},
		},
	}
	if err := f.service.applyRouteRecordAcceptance(ctx, &RouterDecision{TaskID: task.ID}, task, action); err != nil {
		t.Fatalf("applyRouteRecordAcceptance: %v", err)
	}
	items, err := f.tasks.ListAcceptanceItems(ctx, task.ID, "")
	if err != nil {
		t.Fatalf("ListAcceptanceItems: %v", err)
	}
	if len(items) != 1 || items[0].RunID != "" {
		t.Fatalf("acceptance items = %+v, want one row in the direct (empty run) namespace", items)
	}
}

// 显式绑定到一个已经丢失的 Run 仍必须报错：那是数据不一致，不能静默改写成
// 「直连无 Run」。
func TestApplyRouteRecordAcceptanceRejectsMissingBoundRun(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if _, err := f.tasks.db.ExecContext(ctx, `
INSERT INTO task_execution_engines(task_id, engine, workflow_run_id, updated_at)
VALUES(?, ?, ?, ?)`,
		task.ID, string(EngineWorkflow), "run-missing", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("seed engine binding: %v", err)
	}
	err = f.service.applyRouteRecordAcceptance(ctx, &RouterDecision{TaskID: task.ID}, task, RouterAction{
		Seq:  0,
		Kind: RouterActionRecordAcceptance,
		Items: []AcceptanceItemInput{
			{Text: "不应落库", EvidenceClass: AcceptanceSelfReport},
		},
	})
	if !errors.Is(err, ErrWorkflowRunNotFound) {
		t.Fatalf("err = %v, want ErrWorkflowRunNotFound", err)
	}
}

// 其他存储错误原样上抛，不能被「无 Run 合法」的分支吞掉。
func TestApplyRouteRecordAcceptancePropagatesStoreErrors(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if err := f.tasks.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	err = f.service.applyRouteRecordAcceptance(ctx, &RouterDecision{TaskID: task.ID}, task, RouterAction{
		Seq:  0,
		Kind: RouterActionRecordAcceptance,
		Items: []AcceptanceItemInput{
			{Text: "不应落库", EvidenceClass: AcceptanceSelfReport},
		},
	})
	if err == nil || errors.Is(err, ErrWorkflowRunNotFound) {
		t.Fatalf("err = %v, want a generic store error", err)
	}
}
