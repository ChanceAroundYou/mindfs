package kanban

import (
	"context"
	"testing"
)

// 「暂停/终止」= 停掉正在跑的东西，任务落可恢复的 paused（不是取消）：
// Workflow Run 在跑 → 节点行与投影取消，任务 paused；被打断的回合不能显示成
// 红色失败 —— 标记登记簿必须跨实例可见。terminate 现为 pause 的弃用别名，
// 行为与落点一致。

// Terminations 用完后即失效：同一轮不能因为标记残留而在下次正常失败时被吞掉。
func TestTurnTerminationsConsumeOnce(t *testing.T) {
	reg := newTurnTerminations()
	reg.Mark("act-1")
	if !reg.Consume("act-1") {
		t.Fatal("first Consume must report the marker")
	}
	if reg.Consume("act-1") {
		t.Fatal("marker must be single-use, otherwise a later real failure reads as user stop")
	}
	if reg.Consume("missing") {
		t.Fatal("unknown id must not report a marker")
	}
}

func TestServicePauseStopsWorkflowRun(t *testing.T) {
	ctx := context.Background()
	f := stalledRunFixture(t, RouterSupervisionOn)

	if _, err := f.svc.Terminate(ctx, MoveInput{RootID: f.root.ID, TaskID: "task-1", Reason: "用户点了终止"}); err != nil {
		t.Fatalf("Terminate: %v", err)
	}

	run, err := f.store.WorkflowRunByID(ctx, "run-1")
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if got := run.NodeStates["agent-1"]; got != NodeRunCancelled {
		t.Fatalf("run projection = %q, want %q", got, NodeRunCancelled)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPaused {
		t.Fatalf("task status = %q, want %q after pause", task.Status, StatusPaused)
	}
}