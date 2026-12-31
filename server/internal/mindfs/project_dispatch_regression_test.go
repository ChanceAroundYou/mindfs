package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Task-306 关键隔离回归：Worker 提问的事件驱动送达与答复接续。
// 全部用合成 ID、隔离临时库与测试夹具；不触碰真实历史 ask、任务或审批。

// dispatchInsertQuestionAsk 写入一条合成 Worker 问题（node 来源、question 类型）。
func dispatchInsertQuestionAsk(t *testing.T, store *TaskStore, id, taskID, sessionKey, toolCallID string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(context.Background(), `
INSERT INTO pending_asks (id, task_id, runflow_id, node_id, source, kind, session_key, tool_call_id,
 questions_json, root_id, status, created_at, updated_at)
VALUES (?, ?, '', '', 'node', 'question', ?, ?, '[{"id":"q_0","question":"选 A 还是 B?","allowFreeText":true}]', ?, 'pending', ?, ?)`,
		id, taskID, sessionKey, toolCallID, store.root.ID, now, now); err != nil {
		t.Fatalf("insert question ask %s: %v", id, err)
	}
}

// dispatchInsertApprovalAsk 写入一条合成审批（approval 类型），用于隔离断言。
func dispatchInsertApprovalAsk(t *testing.T, store *TaskStore, id, taskID string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(context.Background(), `
INSERT INTO pending_asks (id, task_id, runflow_id, node_id, source, kind, session_key, tool_call_id,
 questions_json, root_id, status, created_at, updated_at)
VALUES (?, ?, '', '', 'node', 'approval', '', '', '[]', ?, 'pending', ?, ?)`,
		id, taskID, store.root.ID, now, now); err != nil {
		t.Fatalf("insert approval ask %s: %v", id, err)
	}
}

// dispatchAwaitingUserLines 收集项目收件箱里 awaiting_user 事件的正文行。
func dispatchAwaitingUserLines(msgs []ProjectDialogMessage) []string {
	var out []string
	for _, m := range msgs {
		if m.Source != projectTaskEventSource {
			continue
		}
		for _, line := range strings.Split(m.Body, "\n") {
			if strings.Contains(line, "reason=awaiting_user") {
				out = append(out, line)
			}
		}
	}
	return out
}

// dispatchManagedTask 在唤醒夹具上建一个受管任务：真实 freeze→switch 到项目方。
func dispatchManagedTask(t *testing.T, f *lcWakeRouteFixture, id string) int64 {
	t.Helper()
	f.createTask(id)
	f.bindTask(id, 1)
	return lcControlToProject(t, f, id)
}

func TestProjectDispatchAwaitingUserWakeCarriesAskBinding(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	taskA, taskB := "task-dispatch-a", "task-dispatch-b"
	genA := dispatchManagedTask(t, f, taskA)
	genB := dispatchManagedTask(t, f, taskB)
	for _, tc := range []struct {
		task string
		gen  int64
	}{{taskA, genA}, {taskB, genB}} {
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, tc.task, tc.gen, "operator", time.Hour); err != nil {
			t.Fatalf("register pilot %s: %v", tc.task, err)
		}
	}
	if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
		t.Fatal(err)
	}
	askA, askB := "ask-dispatch-a1", "ask-dispatch-b1"
	dispatchInsertQuestionAsk(t, f.e.store, askA, taskA, "worker-session-a", "toolu_dispatch_a")
	dispatchInsertQuestionAsk(t, f.e.store, askB, taskB, "worker-session-b", "toolu_dispatch_b")
	f.sweepOK()

	lines := dispatchAwaitingUserLines(f.messages())
	if len(lines) != 2 {
		t.Fatalf("awaiting_user lines = %#v, want one per task", lines)
	}
	byTask := map[string]string{}
	for _, line := range lines {
		task := strings.Fields(strings.TrimPrefix(line, "- "))[0]
		task = strings.TrimPrefix(task, "task_id=")
		byTask[task] = line
	}
	lineA, okA := byTask[taskA]
	lineB, okB := byTask[taskB]
	if !okA || !okB {
		t.Fatalf("awaiting_user lines lack per-task binding: %#v", lines)
	}
	// 每条唤醒携带自己的 ask_id 与任务绑定，且不得串到别的任务。
	if !strings.Contains(lineA, "ask_id="+askA) || strings.Contains(lineA, askB) {
		t.Errorf("task %s wake line lacks its own ask_id or leaks the other ask: %s", taskA, lineA)
	}
	if !strings.Contains(lineB, "ask_id="+askB) || strings.Contains(lineB, askA) {
		t.Errorf("task %s wake line lacks its own ask_id or leaks the other ask: %s", taskB, lineB)
	}

	// 审批不是提问：approval ask 不得产生 awaiting_user，也不得被当作问题送达。
	approvalAsk := "ask-dispatch-approval"
	dispatchInsertApprovalAsk(t, f.e.store, approvalAsk, taskA)
	seen := len(f.messages())
	f.sweepOK()
	for _, line := range dispatchAwaitingUserLines(f.messages()[seen:]) {
		if strings.Contains(line, approvalAsk) {
			t.Errorf("approval ask surfaced as awaiting_user question: %s", line)
		}
	}

	// 已答复去重：ask 送达后不再重复唤醒同一问题。
	if _, err := f.e.store.db.ExecContext(f.ctx,
		`UPDATE pending_asks SET status='delivered' WHERE id=?`, askA); err != nil {
		t.Fatal(err)
	}
	seen = len(f.messages())
	f.sweepOK()
	for _, line := range dispatchAwaitingUserLines(f.messages()[seen:]) {
		if strings.Contains(line, askA) {
			t.Errorf("answered ask re-fired: %s", line)
		}
	}

	// 重启恢复不重复订阅：再跑一遍恢复不产生第二条同类订阅。
	before := len(f.wakes(taskA))
	f.restart()
	if err := f.svc.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
		t.Fatal(err)
	}
	if after := len(f.wakes(taskA)); after != before {
		t.Fatalf("restart recovery duplicated subscriptions: before=%d after=%d", before, after)
	}
}

func TestProjectDispatchAnswerDedupExpiryAndCrossTask(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	taskA := "task-dispatch-dedup"
	dispatchManagedTask(t, f, taskA)
	asks := NewPendingAskStore(f.e.store.db)

	ask := "ask-dispatch-dedup"
	dispatchInsertQuestionAsk(t, f.e.store, ask, taskA, "worker-session", "toolu_dedup")
	claim := PendingAskAnswerClaim{Answers: PendingAskAnswer{Values: map[string]PendingAskAnswerValue{"q_0": {FreeText: "A"}}}, AnsweredBy: PendingAskActorRouter, ClaimToken: "tok-1"}
	if _, err := asks.ClaimQuestionAnswer(f.ctx, ask, claim); err != nil {
		t.Fatalf("claim: %v", err)
	}
	// 重复答复：已领取的 ask 不能被第二个回答者再次领取。
	if _, err := asks.ClaimQuestionAnswer(f.ctx, ask, PendingAskAnswerClaim{Answers: PendingAskAnswer{Values: map[string]PendingAskAnswerValue{"q_0": {FreeText: "B"}}}, AnsweredBy: PendingAskActorRouter, ClaimToken: "tok-2"}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("duplicate claim err = %v, want ErrPendingAskNotOpen", err)
	}
	if _, err := asks.AcknowledgeAnswerDelivered(f.ctx, ask, PendingAskDeliveryAck{ClaimToken: "tok-1", SessionKey: "worker-session", ToolCallID: "toolu_dedup"}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	// 已答复后再领被拒；重复确认幂等。
	if _, err := asks.ClaimQuestionAnswer(f.ctx, ask, claim); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim after delivered err = %v, want ErrPendingAskNotOpen", err)
	}
	if _, err := asks.AcknowledgeAnswerDelivered(f.ctx, ask, PendingAskDeliveryAck{ClaimToken: "tok-1", SessionKey: "worker-session", ToolCallID: "toolu_dedup"}); err != nil {
		t.Fatalf("re-ack not idempotent: %v", err)
	}

	// 失效 ask 不可答。
	expired := "ask-dispatch-expired"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := f.e.store.db.ExecContext(f.ctx, `
INSERT INTO pending_asks (id, task_id, runflow_id, node_id, source, kind, session_key, tool_call_id,
 questions_json, root_id, status, expires_at, created_at, updated_at)
VALUES (?, ?, '', '', 'node', 'question', 'worker-session', 'toolu_expired',
 '[{"id":"q_0","question":"选 A 还是 B?","allowFreeText":true}]', ?, 'pending', ?, ?, ?)`,
		expired, taskA, f.e.store.root.ID, past, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := asks.ClaimQuestionAnswer(f.ctx, expired, claim); !errors.Is(err, ErrPendingAskExpired) {
		t.Fatalf("expired claim err = %v, want ErrPendingAskExpired", err)
	}

	// 跨任务串答：别的任务的 ask 走本任务路由必须被拒，且原 ask 保持未答复。
	foreign := "ask-dispatch-foreign"
	dispatchInsertQuestionAsk(t, f.e.store, foreign, "task-dispatch-foreign", "worker-session-x", "toolu_foreign")
	svc2, _, store2, task2, _ := answerHarness(t, "run-dispatch-306-foreign")
	activity, err := svc2.ActivityServiceForRoot(task2.RootID)
	if err != nil {
		t.Fatal(err)
	}
	err = activity.applyRouteAnswerAsk(f.ctx, &RouterDecision{ID: "rdec-dispatch-306-foreign", TaskID: task2.ID, RootID: task2.RootID}, task2, nil, nil,
		RouterAction{Seq: 1, AskID: foreign, Answers: map[string]string{"q_0": "A"}, Reason: "串答尝试", Kind: RouterActionAnswerWaiting})
	if err == nil {
		t.Fatal("foreign-task answer accepted, want rejection")
	}
	current, err := asks.GetPendingAsk(f.ctx, foreign)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != PendingAskStatusPending {
		t.Fatalf("foreign ask status = %q after rejected answer, want pending", current.Status)
	}
	_ = store2
}

func TestProjectDispatchAnswerReachesOriginalWorkerAndResumes(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, _ := answerHarness(t, "run-dispatch-306-resume")
	ask := workflowQuestionAskForTask(t, store, task.ID)
	activity, err := svc.ActivityServiceForRoot(task.RootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := activity.applyRouteAnswerAsk(ctx, &RouterDecision{ID: "rdec-dispatch-306-resume", TaskID: task.ID, RootID: task.RootID}, task, nil, nil,
		RouterAction{Seq: 1, AskID: ask.ID, Answers: map[string]string{"q_0": "选 A"}, Reason: "按证据回答", Kind: RouterActionAnswerWaiting}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("worker calls = %d, want answer to resume the node", runner.calls())
	}
	// 答复送达原 Worker 会话：接续尝试复用原 session，提示词带原答复。
	if runner.sessionAt(1) != runner.sessionAt(0) || runner.sessionAt(1) == "" {
		t.Fatalf("resume session = %q, want original worker session", runner.sessionAt(1))
	}
	if !strings.Contains(runner.promptAt(1), "选 A") {
		t.Fatalf("resumed prompt lacks the answer: %q", runner.promptAt(1))
	}
	current, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != PendingAskStatusDelivered {
		t.Fatalf("ask status = %q, want delivered", current.Status)
	}
}
