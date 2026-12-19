package kanban

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// 清场成功后必须搬会话 —— 而且必须由清场自己搬，覆盖自动 / Router / 直接接口 /
// 回合四条路径。以前只有 HTTP 那条路搬、且只搬主会话，workflow 节点会话全都
// 指向已删目录，下一次对话就是 invalid working directory。
func TestFinishTaskWorktreeMovesSessionsThroughHook(t *testing.T) {
	ctx := context.Background()
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)

	var gotRoot, gotTask, gotPath string
	dirStillThere := true
	svc.SetWorktreeSessionsMover(func(_ context.Context, rootID, taskID, path string) (int, []string) {
		gotRoot, gotTask, gotPath = rootID, taskID, path
		_, statErr := os.Stat(path)
		dirStillThere = statErr == nil
		return 2, []string{"sess-a: no agent binding"}
	})

	result, err := svc.FinishTaskWorktree(ctx, FinishWorktreeInput{
		RootID: root.ID, TaskID: taskID, DeleteBranch: true, PruneOrphans: true,
	})
	if err != nil {
		t.Fatalf("FinishTaskWorktree: %v", err)
	}
	if gotRoot != root.ID || gotTask != taskID || gotPath != worktreePath {
		t.Fatalf("mover args = (%q, %q, %q), want (%q, %q, %q)", gotRoot, gotTask, gotPath, root.ID, taskID, worktreePath)
	}
	if dirStillThere {
		t.Fatal("sessions must move after the worktree directory is gone; mover saw the directory still present")
	}
	if result.SessionsMoved != 2 {
		t.Fatalf("SessionsMoved = %d, want 2", result.SessionsMoved)
	}
	if len(result.SessionWarnings) != 1 || !strings.Contains(result.SessionWarnings[0], "sess-a") {
		t.Fatalf("SessionWarnings = %v, want sess-a warning", result.SessionWarnings)
	}
}

// 收尾的「完成」只能在第二段（机械清场）也成功之后写。
//
// 以前回合结束就无条件写 finish_finished，随后异步清场失败只剩一行日志：
// 卡片显示「已完成」，目录却还在，用户只能反复点收尾。
func TestRecordFinishOutcomeWaitsForTeardown(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if _, err := svc.setTaskStatus(ctx, root.ID, taskID, StatusRunning, "test_running", "", false); err != nil {
		t.Fatalf("set running: %v", err)
	}

	svc.RecordFinishOutcome(ctx, root.ID, taskID, false, "合并已成功，但 worktree 里还有没提交的东西")
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("status = %q, want waiting_user after teardown failure", task.Status)
	}
	if !strings.Contains(task.AuxFlags.SessionError, "worktree") {
		t.Fatalf("session_error = %q, want teardown failure reason", task.AuxFlags.SessionError)
	}
	assertLatestFinishEvent(t, store, taskID, "finish_teardown_failed")

	svc.RecordFinishOutcome(ctx, root.ID, taskID, true, "")
	assertLatestFinishEvent(t, store, taskID, "finish_finished")
}

// 冲突解决后的下一轮对话应自动补做机械收尾，不必让用户再点一次按钮。
func TestResumeBlockedWorktreeFinishCompletesAfterUnblock(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	const sessionKey = "sess-main"
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, sessionKey); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	svc.SetSessionRunningProbe(func(string) bool { return false })

	// 收尾回合撞冲突停下来问人：留下失败事件，这就是「pending」。
	if err := store.AddEvent(ctx, TaskEvent{
		ID: "event-finish-turn-failed", TaskID: taskID, Type: "finish_turn_failed",
		Payload: eventPayload(map[string]any{"message": "conflict"}), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AddEvent: %v", err)
	}
	moved := make(chan struct{}, 1)
	svc.SetWorktreeSessionsMover(func(_ context.Context, _, _, _ string) (int, []string) {
		select {
		case moved <- struct{}{}:
		default:
		}
		return 1, nil
	})

	svc.ResumeBlockedWorktreeFinish(root.ID, sessionKey)

	deadline := time.Now().Add(5 * time.Second)
	for {
		if latestFinishEvent(t, store, taskID) == "finish_finished" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("blocked finish was not resumed: latest event = %q", latestFinishEvent(t, store, taskID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.WorktreePath) != "" {
		t.Fatalf("worktree_path = %q, want cleared", task.WorktreePath)
	}
	select {
	case <-moved:
	case <-time.After(2 * time.Second):
		t.Fatal("session mover was not called by the automatic resume")
	}
	assertLatestFinishEvent(t, store, taskID, "finish_finished")
}

// 连续清场失败超过上限就停手，把决定权交回用户（手工「收尾」按钮仍在）。
func TestFinishPendingStopsAfterRepeatedTeardownFailures(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	add := func(eventType string) {
		if err := store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: taskID, Type: eventType,
			Payload: eventPayload(map[string]any{}), CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("AddEvent %s: %v", eventType, err)
		}
	}

	add("finish_finished")
	if pending, err := svc.finishPending(ctx, store, taskID); err != nil || pending {
		t.Fatalf("pending after success = %v, %v; want false, nil", pending, err)
	}
	add("finish_turn_failed")
	if pending, err := svc.finishPending(ctx, store, taskID); err != nil || !pending {
		t.Fatalf("pending after turn failure = %v, %v; want true, nil", pending, err)
	}
	add("finish_teardown_failed")
	if pending, err := svc.finishPending(ctx, store, taskID); err != nil || !pending {
		t.Fatalf("pending after one teardown failure = %v, %v; want true, nil", pending, err)
	}
	add("finish_teardown_failed")
	if pending, err := svc.finishPending(ctx, store, taskID); err != nil || pending {
		t.Fatalf("pending at retry limit = %v, %v; want false, nil", pending, err)
	}
	// 新的一次收尾回合（用户又点了一次）重新获得续跑机会。
	add("finish_turn_failed")
	if pending, err := svc.finishPending(ctx, store, taskID); err != nil || !pending {
		t.Fatalf("pending after a fresh turn failure = %v, %v; want true, nil", pending, err)
	}
}

// 另一个收尾流程先清完归属时，FinishTaskWorktree 必须给出可识别的哨兵错误：
// 并发收尾的落后者不该把对方已完成的收尾改写成 teardown_failed。
func TestFinishTaskWorktreeAbsentSentinel(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	taskBefore, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if err := store.ClearWorktreeRefs(ctx, taskID); err != nil {
		t.Fatalf("ClearWorktreeRefs: %v", err)
	}
	// 已完成的一轮收尾会同时关闭注册表归属；只清任务字段而留着 active 行，
	// 按 E08 的正向语义应能从注册表恢复路径，不是「worktree 已不存在」。
	if err := closeTaskWorktreeEntries(ctx, store, taskID, taskBefore.WorktreePath, taskBefore.WorktreeBranch, ""); err != nil {
		t.Fatalf("closeTaskWorktreeEntries: %v", err)
	}

	_, err = svc.FinishTaskWorktree(ctx, FinishWorktreeInput{RootID: root.ID, TaskID: taskID})
	if !errors.Is(err, ErrWorktreeAbsent) {
		t.Fatalf("FinishTaskWorktree err = %v, want ErrWorktreeAbsent", err)
	}
}

// 归属已经被别的收尾流程清空时，续跑直接结算成功：没有可清场的活，
// 也不能再调 FinishTaskWorktree（它会把空路径报成失败）。
func TestResumeBlockedWorktreeFinishSettlesWhenAlreadyCleared(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	const sessionKey = "sess-main"
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, sessionKey); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	if err := store.ClearWorktreeRefs(ctx, taskID); err != nil {
		t.Fatalf("ClearWorktreeRefs: %v", err)
	}
	if err := store.AddEvent(ctx, TaskEvent{
		ID: "event-turn-failed", TaskID: taskID, Type: "finish_turn_failed",
		Payload: eventPayload(map[string]any{"message": "conflict"}), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AddEvent: %v", err)
	}
	svc.SetSessionRunningProbe(func(string) bool { return false })
	moverCalled := false
	svc.SetWorktreeSessionsMover(func(_ context.Context, _, _, _ string) (int, []string) {
		moverCalled = true
		return 0, nil
	})

	svc.ResumeBlockedWorktreeFinish(root.ID, sessionKey)

	deadline := time.Now().Add(5 * time.Second)
	for latestFinishEvent(t, store, taskID) != "finish_finished" {
		if time.Now().After(deadline) {
			t.Fatalf("already-cleared finish was not settled: latest event = %q", latestFinishEvent(t, store, taskID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if moverCalled {
		t.Fatal("already-cleared resume must not invoke the teardown/session mover")
	}
}

func assertLatestFinishEvent(t *testing.T, store *TaskStore, taskID, eventType string) {
	t.Helper()
	if latest := latestFinishEvent(t, store, taskID); latest != eventType {
		t.Fatalf("latest finish event = %q, want %q", latest, eventType)
	}
}

func latestFinishEvent(t *testing.T, store *TaskStore, taskID string) string {
	t.Helper()
	events, err := store.ListEvents(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	latest := ""
	for _, event := range events {
		switch event.Type {
		case "finish_finished", "finish_turn_failed", "finish_teardown_failed":
			latest = event.Type
		}
	}
	return latest
}
