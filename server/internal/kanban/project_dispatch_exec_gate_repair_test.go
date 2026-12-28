package kanban

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Task-306 返修回归：排队重放保序、换绑/交还失效清行、真实工作流入口的并发峰值。
// 全部用合成 ID、隔离临时库与测试夹具；不触碰真实历史任务、审批或生产服务。

// gateRunner 是并发闸测试专用的阻塞 runner：每次节点回合都阻塞到 release 关闭，
// 让已放行的任务稳定占住 running（占用不滑落），从而能观察「满额时第六个被闸住、
// 释放前不执行」。同时按真实执行记录峰值并发与调用顺序。
type gateRunner struct {
	mu      sync.Mutex
	calls   int
	active  int
	peak    int
	runIDs  []string
	release chan struct{}
}

func (r *gateRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	if key := exec.RunflowNode.SessionKey; key != "" {
		return key, nil
	}
	return "wf-session:" + exec.RunflowNode.ID, nil
}

func (r *gateRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	r.calls++
	r.active++
	if r.active > r.peak {
		r.peak = r.active
	}
	r.runIDs = append(r.runIDs, exec.RunflowNode.RunID)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()
	select {
	case <-r.release:
	case <-ctx.Done():
		return WorkflowNodeResult{}, ctx.Err()
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}, nil
}

func (r *gateRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *gateRunner) peakConcurrency() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peak
}

func (r *gateRunner) executedRunIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.runIDs...)
}

// waitRunnerCalls 轮询直到 runner 被调用至少 n 次或超时；超时不直接判红，
// 由调用方随后的精确断言给出失败事实。
func waitRunnerCalls(t *testing.T, r *gateRunner, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if r.callCount() >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func dispatchGateStatus(t *testing.T, store *TaskStore, taskID string) string {
	t.Helper()
	var status string
	if err := store.db.QueryRowContext(context.Background(), `SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		t.Fatalf("status of %s: %v", taskID, err)
	}
	return status
}

func dispatchGateQueue(t *testing.T, store *TaskStore) []string {
	t.Helper()
	rows, err := store.db.QueryContext(context.Background(),
		`SELECT task_id FROM project_exec_queue WHERE root_id=? ORDER BY queued_at ASC, rowid ASC`, store.root.ID)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("queue row: %v", err)
		}
		out = append(out, id)
	}
	return out
}

// 排队重放保序：满额时 F、G、H 先后入队，再次投递 F（重复 running 写入）——
// 重放不得刷新 F 的队首位置；释放一格后必须仍先执行 F，持续重放不饿死队首。
func TestProjectDispatchExecQueueReplayKeepsOrder(t *testing.T) {
	f := dispatchExecFixture(t)
	ids := []string{"task-gate-replay-a", "task-gate-replay-b", "task-gate-replay-f", "task-gate-replay-g", "task-gate-replay-h"}
	dispatchExecTasks(t, f, ids...)
	project := dispatchExecProjectOf(t, f, ids[0])
	if err := f.svc.SetProjectExecLimit(f.ctx, f.root, project, 2); err != nil {
		t.Fatalf("set limit: %v", err)
	}
	for _, id := range ids[:2] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	for _, id := range ids[2:] {
		if err := dispatchExecStart(t, f, id); !errors.Is(err, ErrProjectExecLimitReached) {
			t.Fatalf("start %s err = %v, want limit reached", id, err)
		}
	}
	if q := dispatchExecQueue(t, f); len(q) != 3 || q[0] != ids[2] || q[1] != ids[3] || q[2] != ids[4] {
		t.Fatalf("queue = %v, want FIFO [%s %s %s]", q, ids[2], ids[3], ids[4])
	}

	// 重放 F：再一次 running 写入。幂等保序 —— F 仍在队首，不被推到 G 后面。
	if err := dispatchExecStart(t, f, ids[2]); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("replay F err = %v, want limit reached", err)
	}
	if q := dispatchExecQueue(t, f); len(q) != 3 || q[0] != ids[2] {
		t.Fatalf("queue after replay = %v, want F still head", q)
	}

	// 释放一格：补位必须先放行 F，而不是 G。
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[0], StatusPending, false); err != nil {
		t.Fatalf("release: %v", err)
	}
	if s := dispatchExecStatus(t, f, ids[2]); s != StatusRunning {
		t.Fatalf("F status after release = %q, want running (replay must not push F behind G)", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 2 || q[0] != ids[3] || q[1] != ids[4] {
		t.Fatalf("queue after backfill = %v, want [%s %s]", q, ids[3], ids[4])
	}
}

// 换绑失效：排队任务被换绑到另一项目或交还任务方（legacy）后，补位拍必须复核
// 当前归属：清行不放行，不在新项目错启、也不凭空占格。
func TestProjectDispatchExecQueueRebindInvalidates(t *testing.T) {
	t.Run("rebind-other-project", func(t *testing.T) {
		f, queued, project := dispatchGateRebindFixture(t)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`UPDATE project_task_cutover SET project_id=?, updated_at=? WHERE root_id=? AND task_id=?`,
			"proj-gate-rebind-other", f.now.Format(time.RFC3339Nano), f.root, queued); err != nil {
			t.Fatalf("rebind: %v", err)
		}
		dispatchGateAssertInvalidated(t, f, project, queued)
	})
	t.Run("hand-back-legacy", func(t *testing.T) {
		f, queued, project := dispatchGateRebindFixture(t)
		if _, err := f.e.store.db.ExecContext(f.ctx,
			`UPDATE project_task_cutover SET owner_side='legacy', updated_at=? WHERE root_id=? AND task_id=?`,
			f.now.Format(time.RFC3339Nano), f.root, queued); err != nil {
			t.Fatalf("hand back: %v", err)
		}
		dispatchGateAssertInvalidated(t, f, project, queued)
	})
}

// dispatchGateRebindFixture 建「一个占用 + 一个排队」的满额现场（上限 1）。
func dispatchGateRebindFixture(t *testing.T) (*lcWakeRouteFixture, string, string) {
	t.Helper()
	f := dispatchExecFixture(t)
	filler := "task-gate-rebind-filler"
	queued := "task-gate-rebind-queued"
	dispatchExecTasks(t, f, filler, queued)
	project := dispatchExecProjectOf(t, f, filler)
	if err := f.svc.SetProjectExecLimit(f.ctx, f.root, project, 1); err != nil {
		t.Fatalf("set limit: %v", err)
	}
	if err := dispatchExecStart(t, f, filler); err != nil {
		t.Fatalf("start filler: %v", err)
	}
	if err := dispatchExecStart(t, f, queued); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("start queued err = %v, want limit reached", err)
	}
	return f, queued, project
}

// dispatchGateAssertInvalidated 释放占用触发补位拍：失效任务保持 pending、清行，
// 原项目占用回到 0（不错启、不空占）。
func dispatchGateAssertInvalidated(t *testing.T, f *lcWakeRouteFixture, project, queued string) {
	t.Helper()
	filler := "task-gate-rebind-filler"
	if err := f.e.store.UpdateTaskStatus(f.ctx, filler, StatusPending, false); err != nil {
		t.Fatalf("release: %v", err)
	}
	if s := dispatchExecStatus(t, f, queued); s != StatusPending {
		t.Fatalf("queued task status = %q, want pending (invalidated, not admitted)", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 0 {
		t.Fatalf("queue = %v, want empty (invalidated row cleared)", q)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 0 {
		t.Fatalf("occupancy = %d, want 0 (no wrong-start slot consumed)", occ)
	}
}

// 真实工作流入口并发峰值：六个不同受管任务同时经 WakeRunflow 唤醒 driver，
// 并发上限 5 —— 按 runner 实际记录断言峰值 ≤5、第六个释放前不执行、释放后
// 补位恰一次放行；满额下的重复唤醒同样不绕过限制。
func TestProjectDispatchExecConcurrencyCapsRealWorkflowPeak(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectDispatchSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	const project = "proj-gate-conc"
	if err := svc.SetProjectExecLimit(ctx, root.ID, project, 5); err != nil {
		t.Fatalf("set limit: %v", err)
	}
	runner := &gateRunner{release: make(chan struct{})}
	svc.SetWorkflowNodeRunner(runner)

	const n = 6
	taskIDs := make([]string, 0, n)
	runIDs := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: fmt.Sprintf("gate-conc-%d", i)})
		if err != nil {
			t.Fatalf("create task %d: %v", i, err)
		}
		id := detail.Task.ID
		dispatchExecSeedCutover(t, store, id, project)
		runID := fmt.Sprintf("run-gate-conc-%d", i)
		if err := store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: runID, TaskID: id, Revision: 1, Graph: agentGraph("build")}); err != nil {
			t.Fatalf("create run %d: %v", i, err)
		}
		taskIDs = append(taskIDs, id)
		runIDs = append(runIDs, runID)
	}

	// 同步屏障：六个真实工作流入口同时起唤。
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, id := range taskIDs {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := svc.WakeRunflow(ctx, root.ID, id, "test"); err != nil {
				t.Errorf("wake %s: %v", id, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	waitRunnerCalls(t, runner, 5)
	// 被闸住的任务是并发唤醒下竞态输家的任一个 —— 顺序不确定，从队列实际
	// 找出它，再对它断言（不能假定是第六个创建的任务）。
	var gated string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && gated == "" {
		if q := dispatchGateQueue(t, store); len(q) == 1 {
			gated = q[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gated == "" {
		t.Fatalf("queue = %v, want exactly one gated task", dispatchGateQueue(t, store))
	}
	runOf := make(map[string]string, n)
	for i := range taskIDs {
		runOf[taskIDs[i]] = runIDs[i]
	}
	gatedRun := runOf[gated]
	// 被闸任务的 driver 必须已干净停住（排队，而非阻塞在 runner 里）。
	waitRuntimeIdle(t, svc, root.ID, gated)
	if c := runner.callCount(); c != 5 {
		t.Fatalf("runner calls = %d, want 5 (gated task stopped before its runner call)", c)
	}
	if p := runner.peakConcurrency(); p > 5 {
		t.Fatalf("runner peak = %d, want <= 5", p)
	}
	for _, rid := range runner.executedRunIDs() {
		if rid == gatedRun {
			t.Fatal("gated task executed before release")
		}
	}
	if s := dispatchGateStatus(t, store, gated); s != StatusPending {
		t.Fatalf("gated task status = %q, want pending (queued)", s)
	}

	// 满额下的重复唤醒：仍不执行、不绕过限制。
	if err := svc.WakeRunflow(ctx, root.ID, gated, "again"); err != nil {
		t.Fatalf("duplicate wake: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, gated)
	if c := runner.callCount(); c != 5 {
		t.Fatalf("runner calls after duplicate wake = %d, want 5", c)
	}

	// 释放：被闸任务经补位放行恰一次执行，峰值仍 ≤5，队列清空。
	// 补位是事件驱动的异步链路（释放钩子 → tick → 放行 → 唤醒 driver），
	// 被闸任务的 runflow 在干净停住后本就 idle，waitRuntimeIdle 会立刻返回 ——
	// 必须以 runner 实际计数为准轮询到第六次调用，再确认各 runflow 落定。
	close(runner.release)
	waitRunnerCalls(t, runner, 6)
	for _, id := range taskIDs {
		waitRuntimeIdle(t, svc, root.ID, id)
	}
	if c := runner.callCount(); c != 6 {
		t.Fatalf("runner calls after release = %d, want 6", c)
	}
	if p := runner.peakConcurrency(); p > 5 {
		t.Fatalf("runner peak after release = %d, want <= 5", p)
	}
	executed := runner.executedRunIDs()
	if len(executed) != 6 {
		t.Fatalf("executed runs after release = %d, want 6", len(executed))
	}
	gatedCount := 0
	for _, rid := range executed {
		if rid == gatedRun {
			gatedCount++
		}
	}
	if gatedCount != 1 {
		t.Fatalf("gated task executed %d times after release, want exactly 1 (exactly-once backfill)", gatedCount)
	}
	if q := dispatchGateQueue(t, store); len(q) != 0 {
		t.Fatalf("queue after backfill = %v, want empty (exactly-once backfill)", q)
	}
}

// 唤醒失败回滚：补位放行后唤醒没有完成时，任务从未真正开始 —— 原路放回 pending
// 并恢复排队行，保留原 queued_at（不重排到队尾、不饿死队首）；下一拍按原顺序
// 重新放行恰好一次。WakeRunflow 对合法参数不会失败（只在空 root/task 报参数错），
// 故障注入点无法经公开 API 复现，这里直接调用机制函数覆盖 tick 的唤醒失败路径。
func TestProjectDispatchExecWakeFailureRevertsAdmission(t *testing.T) {
	f := dispatchExecFixture(t)
	store := f.e.store
	filler := "task-gate-revert-filler"
	first := "task-gate-revert-first"
	second := "task-gate-revert-second"
	dispatchExecTasks(t, f, filler, first, second)
	project := dispatchExecProjectOf(t, f, filler)
	if err := f.svc.SetProjectExecLimit(f.ctx, f.root, project, 1); err != nil {
		t.Fatalf("set limit: %v", err)
	}
	if err := dispatchExecStart(t, f, filler); err != nil {
		t.Fatalf("start filler: %v", err)
	}
	if err := dispatchExecStart(t, f, first); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("start first err = %v, want limit reached", err)
	}
	if err := dispatchExecStart(t, f, second); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("start second err = %v, want limit reached", err)
	}
	var firstQueuedAt string
	if err := store.db.QueryRowContext(f.ctx,
		`SELECT queued_at FROM project_exec_queue WHERE root_id=? AND task_id=?`, f.root, first).Scan(&firstQueuedAt); err != nil {
		t.Fatalf("first queued_at: %v", err)
	}

	// 释放占用但不触发钩子（直接 SQL 写）：模拟「格子空了、补位拍未到」的现场。
	if _, err := store.db.ExecContext(f.ctx, `UPDATE tasks SET status=? WHERE id=?`, StatusPending, filler); err != nil {
		t.Fatalf("release filler: %v", err)
	}

	// 放行 first（模拟 tick 的放行段）：转 running、清行，返回原 queued_at。
	admitted, queuedAt, err := f.svc.projectExecAdmitQueued(f.ctx, store, project, first, f.now.Format(time.RFC3339Nano))
	if err != nil || !admitted {
		t.Fatalf("admit first: admitted=%v err=%v", admitted, err)
	}
	if queuedAt != firstQueuedAt {
		t.Fatalf("returned queued_at = %q, want original %q", queuedAt, firstQueuedAt)
	}
	if s := dispatchExecStatus(t, f, first); s != StatusRunning {
		t.Fatalf("first status = %q, want running", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != second {
		t.Fatalf("queue after admit = %v, want [second]", q)
	}

	// 唤醒失败 → 回滚：回到 pending，排队行原样恢复且保留原 queued_at（仍在 second 之前）。
	if err := f.svc.revertExecAdmission(f.ctx, store, project, first, queuedAt); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if s := dispatchExecStatus(t, f, first); s != StatusPending {
		t.Fatalf("first status after revert = %q, want pending", s)
	}
	rows, err := store.db.QueryContext(f.ctx,
		`SELECT task_id, queued_at FROM project_exec_queue WHERE root_id=? ORDER BY queued_at ASC, rowid ASC`, f.root)
	if err != nil {
		t.Fatalf("queue after revert: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatalf("queue row: %v", err)
		}
		ids = append(ids, id)
		if id == first && at != firstQueuedAt {
			t.Fatalf("restored queued_at = %q, want original %q (must not re-queue at tail)", at, firstQueuedAt)
		}
	}
	if len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatalf("queue after revert = %v, want [first second] (original head order)", ids)
	}

	// 下一拍重新放行：first 恰好一次回到 running，队列只剩 second。
	if err := f.svc.projectExecQueueTick(f.ctx, store, f.now); err != nil {
		t.Fatalf("tick after revert: %v", err)
	}
	if s := dispatchExecStatus(t, f, first); s != StatusRunning {
		t.Fatalf("first status after tick = %q, want running", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != second {
		t.Fatalf("queue after re-tick = %v, want [second]", q)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 1 {
		t.Fatalf("occupancy after re-tick = %d, want 1", occ)
	}
}
