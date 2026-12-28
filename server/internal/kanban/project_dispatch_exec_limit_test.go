package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Task-306 关键隔离回归：项目并发执行闸。全部用合成 ID、隔离临时库与测试
// 夹具；不触碰真实历史任务、审批或生产服务。
//
// 覆盖：默认上限 5 与第六个排队、释放后按序恰好补位（事件驱动、无轮询）、
// 可配置上限、取消不堵队、项目隔离、重启重入不超限、满额答疑不阻塞且接续
// 排队、返修满额排队（闸契约）。

// dispatchExecFixture 建唤醒夹具并把释放钩子接到并发闸的补位拍上。
// 夹具直接注入 store，绕过 taskStore() 的默认钩子装配，这里显式接回。
func dispatchExecFixture(t *testing.T) *lcWakeRouteFixture {
	t.Helper()
	f := lcNewWakeRouteFixture(t)
	f.e.store.onExecRelease = func(ctx context.Context, rootID, taskID string) {
		f.svc.projectExecAfterRelease(ctx, rootID, taskID)
	}
	return f
}

// dispatchExecTasks 把若干任务经真实 freeze→switch 切到项目方。
func dispatchExecTasks(t *testing.T, f *lcWakeRouteFixture, ids ...string) {
	t.Helper()
	for _, id := range ids {
		dispatchManagedTask(t, f, id)
	}
}

// dispatchExecProjectOf 返回任务受管的项目；cutover 行必须存在。
func dispatchExecProjectOf(t *testing.T, f *lcWakeRouteFixture, taskID string) string {
	t.Helper()
	var project string
	err := f.e.store.db.QueryRowContext(f.ctx,
		`SELECT project_id FROM project_task_cutover WHERE root_id=? AND task_id=? AND owner_side='project'`,
		f.root, taskID).Scan(&project)
	if err != nil {
		t.Fatalf("cutover project of %s: %v", taskID, err)
	}
	return project
}

// dispatchExecSeedCutover 直接把任务登记到指定项目（第二个项目用，绕开单项目夹具）。
func dispatchExecSeedCutover(t *testing.T, store *TaskStore, taskID, projectID string) {
	if store.scopeSource == nil {
		historicalRouteFixture(t, store)
	}
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(context.Background(), `
INSERT INTO project_task_cutover (root_id, task_id, project_id, context_key, owner_id, node_id,
 root_instance, binding_revision, binding_task_id, session_key, owner_side, phase, generation, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 'project', 'active', 1, ?, ?)
ON CONFLICT(root_id, task_id) DO UPDATE SET owner_side='project', phase='active', updated_at=excluded.updated_at`,
		store.root.ID, taskID, projectID, ProjectMainContextKey, "owner-dispatch", "node-dispatch",
		store.root.ID, taskID, "session-dispatch", now, now); err != nil {
		t.Fatalf("seed cutover %s: %v", taskID, err)
	}
}

func dispatchExecStart(t *testing.T, f *lcWakeRouteFixture, taskID string) error {
	t.Helper()
	return f.e.store.UpdateTaskStatus(f.ctx, taskID, StatusRunning, false)
}

func dispatchExecStatus(t *testing.T, f *lcWakeRouteFixture, taskID string) string {
	t.Helper()
	var status string
	if err := f.e.store.db.QueryRowContext(f.ctx, `SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		t.Fatalf("status of %s: %v", taskID, err)
	}
	return status
}

func dispatchExecOccupancy(t *testing.T, f *lcWakeRouteFixture, project, except string) int {
	t.Helper()
	occ, err := projectExecOccupancy(f.ctx, f.e.store.db, f.root, project, except)
	if err != nil {
		t.Fatalf("occupancy: %v", err)
	}
	return occ
}

func dispatchExecQueue(t *testing.T, f *lcWakeRouteFixture) []string {
	t.Helper()
	rows, err := f.e.store.db.QueryContext(f.ctx,
		`SELECT task_id FROM project_exec_queue WHERE root_id=? ORDER BY queued_at ASC, rowid ASC`, f.root)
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

// 默认上限 5：六个任务峰值不超过 5，第六个排队；释放经钩子事件驱动补位，
// 恰好放行第六个，无需手动拍补位。
func TestProjectDispatchExecLimitCapsSixTasksAtFive(t *testing.T) {
	f := dispatchExecFixture(t)
	ids := []string{"task-exec-cap-1", "task-exec-cap-2", "task-exec-cap-3", "task-exec-cap-4", "task-exec-cap-5", "task-exec-cap-6"}
	dispatchExecTasks(t, f, ids...)
	project := dispatchExecProjectOf(t, f, ids[0])

	for _, id := range ids[:5] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 5 {
		t.Fatalf("occupancy after five starts = %d, want 5", occ)
	}
	err := dispatchExecStart(t, f, ids[5])
	if !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("sixth start err = %v, want ErrProjectExecLimitReached", err)
	}
	if s := dispatchExecStatus(t, f, ids[5]); s != StatusPending {
		t.Fatalf("sixth task status = %q, want pending (queued, not running)", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != ids[5] {
		t.Fatalf("queue = %v, want exactly [%s]", q, ids[5])
	}

	// 释放第一个任务：真实状态写入触发释放钩子→补位拍，第六个自动放行。
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[0], StatusPending, false); err != nil {
		t.Fatalf("release %s: %v", ids[0], err)
	}
	if s := dispatchExecStatus(t, f, ids[5]); s != StatusRunning {
		t.Fatalf("sixth task status after release = %q, want running (event-driven backfill)", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 0 {
		t.Fatalf("queue after backfill = %v, want empty", q)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 5 {
		t.Fatalf("occupancy after backfill = %d, want 5", occ)
	}
	if s := dispatchExecStatus(t, f, ids[0]); s != StatusPending {
		t.Fatalf("released task status = %q, want pending", s)
	}
}

// 可配置上限 + FIFO：满额后按排队顺序放行；取消的排队任务清行不堵队。
func TestProjectDispatchExecLimitFIFOOrderAndCancelledSkip(t *testing.T) {
	f := dispatchExecFixture(t)
	ids := []string{"task-exec-fifo-1", "task-exec-fifo-2", "task-exec-fifo-3", "task-exec-fifo-4"}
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
	if q := dispatchExecQueue(t, f); len(q) != 2 || q[0] != ids[2] || q[1] != ids[3] {
		t.Fatalf("queue = %v, want FIFO [%s %s]", q, ids[2], ids[3])
	}

	// 释放第一个：只放行队首，第二个仍在队列。
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[0], StatusPending, false); err != nil {
		t.Fatalf("release: %v", err)
	}
	if s := dispatchExecStatus(t, f, ids[2]); s != StatusRunning {
		t.Fatalf("head task status = %q, want running", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != ids[3] {
		t.Fatalf("queue = %v, want [%s] still waiting", q, ids[3])
	}

	// 取消第二个排队任务：不堵队，下一次补位拍清行不放行。
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[3], StatusCancelled, false); err != nil {
		t.Fatalf("cancel queued: %v", err)
	}
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[1], StatusPending, false); err != nil {
		t.Fatalf("release second: %v", err)
	}
	if q := dispatchExecQueue(t, f); len(q) != 0 {
		t.Fatalf("queue after cancelled skip = %v, want empty", q)
	}
	if s := dispatchExecStatus(t, f, ids[3]); s != StatusCancelled {
		t.Fatalf("cancelled task status = %q, want cancelled (not revived)", s)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 1 {
		t.Fatalf("occupancy = %d, want 1 (only %s running)", occ, ids[2])
	}
}

// 项目隔离：项目 A 满额不影响项目 B 的执行与排队。
func TestProjectDispatchExecLimitIsolatedPerProject(t *testing.T) {
	f := dispatchExecFixture(t)
	aIDs := []string{"task-exec-iso-a1", "task-exec-iso-a2", "task-exec-iso-a3"}
	dispatchExecTasks(t, f, aIDs...)
	projectA := dispatchExecProjectOf(t, f, aIDs[0])
	if err := f.svc.SetProjectExecLimit(f.ctx, f.root, projectA, 2); err != nil {
		t.Fatalf("set limit A: %v", err)
	}

	const projectB = "proj-dispatch-iso-b"
	bIDs := []string{"task-exec-iso-b1", "task-exec-iso-b2", "task-exec-iso-b3", "task-exec-iso-b4", "task-exec-iso-b5", "task-exec-iso-b6"}
	for _, id := range bIDs {
		f.createTask(id)
		dispatchExecSeedCutover(t, f.e.store, id, projectB)
	}

	for _, id := range aIDs[:2] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start A %s: %v", id, err)
		}
	}
	if err := dispatchExecStart(t, f, aIDs[2]); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("A third start err = %v, want limit reached", err)
	}
	// B 的默认上限 5：A 满额时 B 照常放行五个。
	for _, id := range bIDs[:5] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start B %s while A full: %v", id, err)
		}
	}
	if err := dispatchExecStart(t, f, bIDs[5]); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("B sixth start err = %v, want limit reached", err)
	}
	if occ := dispatchExecOccupancy(t, f, projectB, ""); occ != 5 {
		t.Fatalf("B occupancy = %d, want 5", occ)
	}
	// 释放 A 的一个任务只补 A 的队，B 不动。
	if err := f.e.store.UpdateTaskStatus(f.ctx, aIDs[0], StatusPending, false); err != nil {
		t.Fatalf("release A: %v", err)
	}
	if s := dispatchExecStatus(t, f, aIDs[2]); s != StatusRunning {
		t.Fatalf("A queued task status = %q, want running", s)
	}
	if occ := dispatchExecOccupancy(t, f, projectB, ""); occ != 5 {
		t.Fatalf("B occupancy changed after A release = %d, want 5", occ)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != bIDs[5] {
		t.Fatalf("queue = %v, want only B's sixth still queued", q)
	}
}

// 重启重入：恢复把在跑任务置回 pending 后，经真实开始入口重入仍不超上限；
// 超限者排队，释放后补位。
func TestProjectDispatchRestartReentryRespectsLimit(t *testing.T) {
	f := dispatchExecFixture(t)
	ids := []string{"task-exec-restart-1", "task-exec-restart-2", "task-exec-restart-3", "task-exec-restart-4", "task-exec-restart-5", "task-exec-restart-6"}
	dispatchExecTasks(t, f, ids...)
	project := dispatchExecProjectOf(t, f, ids[0])
	for _, id := range ids[:5] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	if err := dispatchExecStart(t, f, ids[5]); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("sixth start err = %v, want limit reached", err)
	}

	// 模拟重启恢复：在管任务先被恢复路径置回 pending（直接 SQL，模拟恢复拍）。
	if _, err := f.e.store.db.ExecContext(f.ctx,
		`UPDATE tasks SET status=?, updated_at=? WHERE root_id=? AND id IN (?,?)`,
		StatusPending, time.Now().UTC().Format(time.RFC3339Nano), f.root, ids[0], ids[1]); err != nil {
		t.Fatalf("reset in-flight: %v", err)
	}
	for _, id := range ids[2:] {
		if _, err := f.e.store.db.ExecContext(f.ctx, `UPDATE tasks SET status=? WHERE id=?`, StatusPending, id); err != nil {
			t.Fatalf("reset %s: %v", id, err)
		}
	}

	// 重入经真实开始入口：前五个放行，第六个再次排队，峰值始终 ≤5。
	for _, id := range ids[:5] {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("re-entry %s: %v", id, err)
		}
	}
	if err := dispatchExecStart(t, f, ids[5]); !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("re-entry sixth err = %v, want limit reached", err)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 5 {
		t.Fatalf("occupancy after re-entry = %d, want 5", occ)
	}
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[0], StatusPending, false); err != nil {
		t.Fatalf("release: %v", err)
	}
	if s := dispatchExecStatus(t, f, ids[5]); s != StatusRunning {
		t.Fatalf("sixth after re-entry release = %q, want running", s)
	}
}

// 满额答疑不阻塞：答复照常提交并送达（ask delivered），但接续执行排队；
// 释放一个占用后事件驱动放行，答复进入原 Worker 会话恢复执行。
func TestProjectDispatchAnswerWhileFullQueuesContinuation(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, _ := answerHarness(t, "run-dispatch-306-full")

	// 把任务停到 pending（等待接续的形态），并在该库上启用项目基建与闸。
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusPending, false); err != nil {
		t.Fatalf("park task: %v", err)
	}
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectDispatchSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	const project = "proj-dispatch-full"
	dispatchExecSeedCutover(t, store, task.ID, project)
	if err := svc.SetProjectExecLimit(ctx, task.RootID, project, 5); err != nil {
		t.Fatalf("set limit: %v", err)
	}

	// 五个占用任务填满项目。
	var fillers []string
	for i := 1; i <= 5; i++ {
		detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: task.RootID, Name: "filler"})
		if err != nil {
			t.Fatalf("create filler %d: %v", i, err)
		}
		id := detail.Task.ID
		fillers = append(fillers, id)
		dispatchExecSeedCutover(t, store, id, project)
		if err := store.UpdateTaskStatus(ctx, id, StatusRunning, false); err != nil {
			t.Fatalf("start filler %d: %v", i, err)
		}
	}
	occ, err := projectExecOccupancy(ctx, store.db, task.RootID, project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if occ != 5 {
		t.Fatalf("occupancy = %d, want 5 fillers", occ)
	}

	// 满额下答复：不报错、ask 送达，但执行接续被排队，Worker 不被立即调用。
	ask := workflowQuestionAskForTask(t, store, task.ID)
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := activity.applyRouteAnswerAsk(ctx, &RouterDecision{ID: "rdec-dispatch-306-full", TaskID: task.ID, RootID: task.RootID}, task, nil, nil,
		RouterAction{Seq: 1, AskID: ask.ID, Answers: map[string]string{"q_0": "选 A"}, Reason: "按证据回答", Kind: RouterActionAnswerWaiting}); err != nil {
		t.Fatalf("answer while full: %v", err)
	}
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != PendingAskStatusDelivered {
		t.Fatalf("ask status = %q, want delivered (answering is never blocked by the gate)", current.Status)
	}
	if runner.calls() != 1 {
		t.Fatalf("worker calls = %d, want 1 (continuation queued, not resumed)", runner.calls())
	}
	var status string
	if err := store.db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, task.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusPending {
		t.Fatalf("task status = %q, want pending (queued continuation)", status)
	}
	var queued int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM project_exec_queue WHERE root_id=? AND task_id=?`, task.RootID, task.ID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("queue rows for task = %d, want 1", queued)
	}

	// 释放一个占用：事件驱动补位放行任务，答复进入原会话恢复执行。
	if err := store.UpdateTaskStatus(ctx, fillers[0], StatusPending, false); err != nil {
		t.Fatalf("release filler: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("worker calls = %d, want 2 (continuation resumed after backfill)", runner.calls())
	}
	if !strings.Contains(runner.promptAt(1), "选 A") {
		t.Fatalf("resumed prompt lacks the answer:\n%s", runner.promptAt(1))
	}
	if runner.sessionAt(1) != runner.sessionAt(0) || runner.sessionAt(1) == "" {
		t.Fatalf("resume session = %q, want original worker session", runner.sessionAt(1))
	}
	// 放行后排队行已清；本轮收尾后任务头按生产语义回到 pending（等任务级验收）。
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM project_exec_queue WHERE root_id=? AND task_id=?`, task.RootID, task.ID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("queue rows after backfill = %d, want 0", queued)
	}
}

// 返修满额排队（闸契约）：返修路径在持有 writer lock 的事务里经同一把闸，
// 满额时提交排队事实、标记 hit、不改任务状态；无 state 的调用方得到明确错误。
func TestProjectDispatchRepairGateQueuesWhenFull(t *testing.T) {
	f := dispatchExecFixture(t)
	ids := []string{"task-exec-repair-1", "task-exec-repair-2", "task-exec-repair-3", "task-exec-repair-4", "task-exec-repair-5"}
	dispatchExecTasks(t, f, ids...)
	project := dispatchExecProjectOf(t, f, ids[0])
	for _, id := range ids {
		if err := dispatchExecStart(t, f, id); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}

	// 返修目标：另一个受管任务（存在、pending、满额）。
	target := "task-exec-repair-target"
	dispatchExecTasks(t, f, target)
	run := &Runflow{ID: "run-exec-repair-target", TaskID: target, Revision: 1, Graph: agentGraph("build")}
	if err := f.e.store.CreateRunflowAndSetEngine(f.ctx, run); err != nil {
		t.Fatal(err)
	}

	tx, err := f.e.store.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	state := &projectRepairGateState{}
	guardCtx := context.WithValue(f.ctx, projectRepairGateStateKey{}, state)
	if err := guardProjectRepairTx(guardCtx, tx, run, RunflowNode{ID: "node-exec-repair-target"}, f.now); err != nil {
		t.Fatalf("repair gate err = %v, want nil (queue committed, hit marked)", err)
	}
	if !state.hit {
		t.Fatal("repair gate did not mark hit at full limit")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if s := dispatchExecStatus(t, f, target); s != StatusPending {
		t.Fatalf("target status = %q, want pending (repair queues, does not start)", s)
	}
	if q := dispatchExecQueue(t, f); len(q) != 1 || q[0] != target {
		t.Fatalf("queue = %v, want [%s]", q, target)
	}

	// 无 state 的调用方（普通开始路径语义）命中即返回明确错误。
	tx2, err := f.e.store.db.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = gateProjectExecInTx(f.ctx, tx2, target, f.now, nil)
	_ = tx2.Rollback()
	if !errors.Is(err, ErrProjectExecLimitReached) {
		t.Fatalf("ungated-state err = %v, want ErrProjectExecLimitReached", err)
	}

	// 释放一格后补位拍放行返修目标。
	if err := f.e.store.UpdateTaskStatus(f.ctx, ids[0], StatusPending, false); err != nil {
		t.Fatalf("release: %v", err)
	}
	if s := dispatchExecStatus(t, f, target); s != StatusRunning {
		t.Fatalf("target after backfill = %q, want running", s)
	}
	if occ := dispatchExecOccupancy(t, f, project, ""); occ != 5 {
		t.Fatalf("occupancy = %d, want 5", occ)
	}
}
