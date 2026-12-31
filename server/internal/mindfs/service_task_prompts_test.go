package mindfs

import (
	"context"
	"testing"
)

// activityRowCount 数 task_activities 里的行：新运行时的提问路径不允许再写这张表。
func activityRowCount(t *testing.T, store *TaskStore) int {
	t.Helper()
	var count int
	if err := store.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM task_activities`).Scan(&count); err != nil {
		t.Fatalf("count task_activities: %v", err)
	}
	return count
}

func recordQuestion(t *testing.T, svc *ActivityService, taskID, sessionKey, toolUseID, body, payload string) (*TaskActivity, bool) {
	t.Helper()
	act, created, err := svc.RecordTaskQuestion(context.Background(), TaskQuestionInput{
		TaskID: taskID, SessionKey: sessionKey, ToolUseID: toolUseID,
		Body: body, PayloadJSON: payload,
	})
	if err != nil {
		t.Fatalf("record question: %v", err)
	}
	return act, created
}

func pendingAskByID(t *testing.T, store *TaskStore, id string) PendingAsk {
	t.Helper()
	ask, err := NewPendingAskStore(store.db).GetPendingAsk(context.Background(), id)
	if err != nil {
		t.Fatalf("get pending ask %s: %v", id, err)
	}
	return ask
}

const questionPayload = `{"questions":[{"question":"继续吗？","options":[{"label":"继续"},{"label":"停止"}]}]}`

func TestRecordTaskQuestionCreatesPendingAsk(t *testing.T) {
	f := setupActivityService(t)
	run := &Runflow{ID: "run-pa", TaskID: "task-1", Revision: 1, Graph: wfDef(wfNode("agent-1", NodeKindAgent))}
	if err := f.tasks.CreateRunflowAndSetEngine(context.Background(), run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := f.tasks.UpsertRunflowNode(context.Background(), RunflowNode{
		ID: "nr-pa", RunID: "run-pa", NodeID: "agent-1",
		Status: RunflowNodeRunning, SessionKey: "sess-1",
	}); err != nil {
		t.Fatalf("upsert node run: %v", err)
	}

	act, created := recordQuestion(t, f.service, "task-1", "sess-1", "tool-1", "继续吗？", questionPayload)
	if !created {
		t.Fatal("first record must report created")
	}
	// 幂等重放：同一 (session, tool) 再来一次不新建，也不产生第二份历史。
	_, replayed := recordQuestion(t, f.service, "task-1", "sess-1", "tool-1", "继续吗？", questionPayload)
	if replayed {
		t.Fatal("replay must not report created")
	}
	if count := activityRowCount(t, f.tasks); count != 0 {
		t.Fatalf("task_activities rows = %d, want 0", count)
	}

	ask := pendingAskByID(t, f.tasks, act.ID)
	if ask.Source != PendingAskSourceNode || ask.Kind != PendingAskKindQuestion ||
		ask.TaskID != "task-1" || ask.RunflowID != "run-pa" || ask.NodeID != "agent-1" ||
		ask.RootID != f.root.ID || len(ask.Questions) != 1 ||
		ask.Status != PendingAskStatusPending {
		t.Fatalf("pending ask = %+v", ask)
	}
	if ask.Questions[0].Question != "继续吗？" || len(ask.Questions[0].Options) != 2 {
		t.Fatalf("questions = %+v", ask.Questions)
	}
	// 投影保持旧调用方熟悉的形状：正文、类型、等待态。
	if act.Type != ActivityTypeQuestion || act.Status != ActivityStatusWaitingUser ||
		act.Body != "继续吗？" || act.SessionKey != "sess-1" || act.ToolUseID != "tool-1" {
		t.Fatalf("projection = %+v", act)
	}
}

func TestRecordTaskQuestionFallsBackToFreeTextQuestion(t *testing.T) {
	f := setupActivityService(t)
	// 载荷解析不出结构化问题（例如直接聊天的空 questions）时，摘要兜底成一条
	// 可自由作答的问题，统一回答入口仍然收得了口。
	act, _ := recordQuestion(t, f.service, "task-1", "sess-chat", "tool-chat", "怎么走？", `{"questions":[]}`)
	ask := pendingAskByID(t, f.tasks, act.ID)
	if len(ask.Questions) != 1 || !ask.Questions[0].AllowFreeText || ask.Questions[0].Question != "怎么走？" {
		t.Fatalf("fallback questions = %+v", ask.Questions)
	}
	if count := activityRowCount(t, f.tasks); count != 0 {
		t.Fatalf("task_activities rows = %d, want 0", count)
	}
}

func TestRecordTaskQuestionRequiresIdentity(t *testing.T) {
	f := setupActivityService(t)
	for _, in := range []TaskQuestionInput{
		{SessionKey: "s", ToolUseID: "t"},
		{TaskID: "task-1", ToolUseID: "t"},
		{TaskID: "task-1", SessionKey: "s"},
	} {
		if _, _, err := f.service.RecordTaskQuestion(context.Background(), in); err == nil {
			t.Fatalf("identity %+v accepted", in)
		}
	}
}

func TestMarkTaskQuestionAnsweredDeliversPendingAsk(t *testing.T) {
	f := setupActivityService(t)
	act, _ := recordQuestion(t, f.service, "task-1", "sess-1", "tool-1", "继续吗？", questionPayload)

	_, changed, err := f.service.MarkTaskQuestionAnswered(context.Background(), "sess-1", "tool-1", map[string]string{"q_0": "继续"})
	if err != nil {
		t.Fatalf("mark answered: %v", err)
	}
	if !changed {
		t.Fatal("first answer must report changed")
	}
	ask := pendingAskByID(t, f.tasks, act.ID)
	if ask.Status != PendingAskStatusDelivered || ask.AnswerClaimToken == "" {
		t.Fatalf("delivered ask = %+v", ask)
	}
	answer := ask.Answer.Values["q_0"]
	if len(answer.Selected) != 1 || answer.Selected[0] != "opt_0" {
		t.Fatalf("answer = %+v, want opt_0", answer)
	}
	// 重复提交幂等：先到的答案赢，不再改动。
	_, changed, err = f.service.MarkTaskQuestionAnswered(context.Background(), "sess-1", "tool-1", map[string]string{"q_0": "停止"})
	if err != nil || changed {
		t.Fatalf("replay changed=%v err=%v", changed, err)
	}
	if again := pendingAskByID(t, f.tasks, act.ID); again.Answer.Values["q_0"].Selected[0] != "opt_0" {
		t.Fatalf("replay overwrote answer: %+v", again.Answer)
	}
	if count := activityRowCount(t, f.tasks); count != 0 {
		t.Fatalf("task_activities rows = %d, want 0", count)
	}
}

func TestSilentCompletionKeepsAskPendingForLateAnswer(t *testing.T) {
	f := setupActivityService(t)
	act, _ := recordQuestion(t, f.service, "task-1", "sess-1", "tool-1", "继续吗？", questionPayload)

	// tool_call_update complete 先到且不带答案：待办保持 pending，迟到的答案
	// 仍能收口（旧行为里卡先 completed、答案后补 payload 的等价语义）。
	_, changed, err := f.service.MarkTaskQuestionAnswered(context.Background(), "sess-1", "tool-1", nil)
	if err != nil || changed {
		t.Fatalf("silent completion changed=%v err=%v", changed, err)
	}
	if ask := pendingAskByID(t, f.tasks, act.ID); ask.Status != PendingAskStatusPending {
		t.Fatalf("ask after silent completion = %+v", ask)
	}
	if _, _, err := f.service.MarkTaskQuestionAnswered(context.Background(), "sess-1", "tool-1", map[string]string{"q_0": "继续"}); err != nil {
		t.Fatalf("late answer: %v", err)
	}
	if ask := pendingAskByID(t, f.tasks, act.ID); ask.Status != PendingAskStatusDelivered {
		t.Fatalf("late answer did not deliver: %+v", ask)
	}
}

func TestCloseOpenTaskQuestionsClosesOnlySessionAsks(t *testing.T) {
	f := setupActivityService(t)
	// 同会话的新提问会收口旧提问（supersede），所以这里每个会话只留一张开放。
	open, _ := recordQuestion(t, f.service, "task-1", "sess-1", "tool-open", "开放", questionPayload)
	done, _ := recordQuestion(t, f.service, "task-1", "sess-2", "tool-done", "已答", questionPayload)
	if _, _, err := f.service.MarkTaskQuestionAnswered(context.Background(), "sess-2", "tool-done", map[string]string{"q_0": "继续"}); err != nil {
		t.Fatalf("answer done: %v", err)
	}

	closed, err := f.service.CloseOpenTaskQuestions(context.Background(), "sess-1", "turn ended")
	if err != nil || closed != 1 {
		t.Fatalf("close = %d, %v", closed, err)
	}
	if ask := pendingAskByID(t, f.tasks, open.ID); ask.Status != PendingAskStatusCancelled {
		t.Fatalf("open ask = %+v, want cancelled", ask)
	}
	if ask := pendingAskByID(t, f.tasks, done.ID); ask.Status != PendingAskStatusDelivered {
		t.Fatalf("answered ask = %+v, want delivered", ask)
	}
}

func TestRecordTaskQuestionSupersedesOlderAskInSession(t *testing.T) {
	f := setupActivityService(t)
	old, _ := recordQuestion(t, f.service, "task-1", "sess-1", "tool-old", "旧问题", questionPayload)
	fresh, created := recordQuestion(t, f.service, "task-1", "sess-1", "tool-new", "新问题", questionPayload)
	if !created {
		t.Fatal("second question must be created")
	}
	if ask := pendingAskByID(t, f.tasks, old.ID); ask.Status != PendingAskStatusCancelled {
		t.Fatalf("old ask = %+v, want cancelled", ask)
	}
	if ask := pendingAskByID(t, f.tasks, fresh.ID); ask.Status != PendingAskStatusPending {
		t.Fatalf("new ask = %+v, want pending", ask)
	}
}

func TestRecordTaskQuestionOnlySupersedesSameSession(t *testing.T) {
	f := setupActivityService(t)
	a1, _ := recordQuestion(t, f.service, "task-1", "sess-a", "tool-a1", "A1", questionPayload)
	b1, _ := recordQuestion(t, f.service, "task-1", "sess-b", "tool-b1", "B1", questionPayload)

	recordQuestion(t, f.service, "task-1", "sess-a", "tool-a2", "A2", questionPayload)
	// sess-a 的旧卡被新提问收口；sess-b 的卡不受影响。
	if ask := pendingAskByID(t, f.tasks, a1.ID); ask.Status != PendingAskStatusCancelled {
		t.Fatalf("sess-a old ask = %+v, want cancelled", ask)
	}
	if ask := pendingAskByID(t, f.tasks, b1.ID); ask.Status != PendingAskStatusPending {
		t.Fatalf("sess-b ask = %+v, want pending", ask)
	}
}
