package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 旧库崩溃恢复（兼容面）：Runflow「另存 Workflow」的审批卡曾经是 Activity 行
// （type workflow-publish）。2026-12-21 起新审批只落统一 pending_asks，不再写
// Activity；这套结算只服务于旧库里重启时仍停在 running 的老卡。

func insertLegacySaveCard(t *testing.T, store *TaskStore, task Task, cardID string, card workflowPublishCard) *TaskActivity {
	t.Helper()
	payload, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("marshal legacy card: %v", err)
	}
	act := &TaskActivity{
		ID: cardID, TaskID: task.ID, RootID: task.RootID,
		Type: ActivityTypeWorkflowPublish, Author: "router", Role: "router",
		Body: "legacy stuck card", Status: ActivityStatusRunning,
		PayloadJSON: string(payload),
	}
	if err := NewActivityStore(store.db).Insert(context.Background(), act); err != nil {
		t.Fatalf("insert legacy card: %v", err)
	}
	return act
}

// 重启后已批准但未收尾的老卡收成 completed，不重复创建定义。
func TestRecoverySettlesApprovedSaveCardWithoutRecreating(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}

	savedID := "wf-saved-1"
	if _, err := commitWorkflowPublish(context.Background(), workflows, WorkflowPublishRequest{
		WorkflowID: savedID, Name: "saved", Scope: WorkflowScopeProject,
		Graph: run.Graph,
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed saved workflow: %v", err)
	}
	act := insertLegacySaveCard(t, store, task, "activity:legacy-1", workflowPublishCard{
		Request:    WorkflowPublishRequest{SourceRunID: run.ID, SavedWorkflowID: savedID},
		DecisionID: "dec-legacy-1",
	})

	svc.settleStuckRunflowSaveCards(context.Background(), store)

	stored, err := NewActivityStore(store.db).Get(context.Background(), act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != ActivityStatusCompleted {
		t.Fatalf("status = %q, want completed", stored.Status)
	}
	if !strings.Contains(stored.Body, savedID) {
		t.Fatalf("card body = %q, want it to reference saved workflow %q", stored.Body, savedID)
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("settle created %d workflows total, want still 1", n)
	}
}

// 重启后批准了但保存没落盘的老卡收成 failed，不创建定义。
func TestRecoveryFailsUnappliedSaveCard(t *testing.T) {
	svc, store, run, _ := newRunflowEditFixture(t)
	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	act := insertLegacySaveCard(t, store, task, "activity:legacy-2", workflowPublishCard{
		Request:    WorkflowPublishRequest{SourceRunID: run.ID},
		DecisionID: "dec-legacy-2",
	})

	svc.settleStuckRunflowSaveCards(context.Background(), store)

	stored, err := NewActivityStore(store.db).Get(context.Background(), act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != ActivityStatusFailed {
		t.Fatalf("status = %q, want failed", stored.Status)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("settle created %d workflows, want 0", n)
	}
}
