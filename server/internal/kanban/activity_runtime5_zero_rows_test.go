package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 运行时五的零活动行回归（用户留言真值）：新运行时的用户留言不落
// task_activities，持久真值是 router_decisions.brief_json 的 trigger.user_message。
// 这里钉住完成复核、回合摘要、事件简报与 brief 背景四条读路径都能从新真值
// 拿到非空正文，且全程 0 活动行；旧库行只走显式的兼容回落。

func newRuntime5Fixture(t *testing.T, taskID string) (*TaskStore, string) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("rt5-root", "rt5-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: taskID + "-event", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return store, root.ID
}

// insertUserMessageDecision 落一条新运行时的用户留言决策：正文只在 brief 的
// trigger.user_message 里，不写任何活动行。
func insertUserMessageDecision(t *testing.T, store *TaskStore, taskID, rootID, messageID, body string, at time.Time) {
	t.Helper()
	brief := SituationBrief{
		Task: RouterBriefTask{ID: taskID, RootID: rootID},
		Trigger: RouterBriefTrigger{
			Kind: RouterTriggerUserMessage,
			Ref:  messageID,
			UserMessage: &RouterBriefUserMessage{
				ID: messageID, Body: body, At: at.UTC().Format(rfc3339),
			},
		},
	}
	raw, err := json.Marshal(brief)
	if err != nil {
		t.Fatalf("marshal brief: %v", err)
	}
	if err := NewRouterStore(store.db).InsertDecision(context.Background(), &RouterDecision{
		ID:          "dec-" + messageID,
		TaskID:      taskID,
		RootID:      rootID,
		TurnID:      "msg:" + messageID,
		TriggerKind: RouterTriggerUserMessage,
		TriggerRef:  messageID,
		BriefJSON:   string(raw),
		Status:      RouterDecisionApplied,
		CreatedAt:   at,
	}); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
}

func assertRuntime5NoActivityRows(t *testing.T, store *TaskStore, taskID string) {
	t.Helper()
	rows, err := NewActivityStore(store.db).ListIncludingHidden(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("task_activities rows = %+v, want 0", rows)
	}
}

func TestRuntime5UserMessageTruthFeedsVerifierSummaryAndEventBrief(t *testing.T) {
	ctx := context.Background()
	store, rootID := newRuntime5Fixture(t, "task-rt5-user-truth")
	msgAt := time.Now().UTC().Add(-time.Minute)
	insertUserMessageDecision(t, store, "task-rt5-user-truth", rootID, "msg-1",
		"把导出报告修好，数字要和源数据一致。", msgAt)

	// 1) 完成复核：用户诉求正文非空（旧路径会拿到空串 —— 留言行已删）。
	if got := latestUserMessageBody(ctx, store, "task-rt5-user-truth"); got == "" {
		t.Fatal("latestUserMessageBody empty: new-runtime user message not visible to verifier")
	}

	// 2) 前置留言查询：ID 即 message_queue 消息 ID，正文非空。
	activity, err := NewActivityStore(store.db).PrecedingUserMessage(ctx, "task-rt5-user-truth", time.Now().UTC().Add(time.Hour), "")
	if err != nil || activity == nil {
		t.Fatalf("PrecedingUserMessage = %v, %v", activity, err)
	}
	if activity.ID != "msg-1" || !strings.Contains(activity.Body, "导出报告") {
		t.Fatalf("preceding user message = %+v", activity)
	}

	// 3) 事件简报：user_activity_id 是消息 ID 时补回原始正文。
	brief := &SituationBrief{Task: RouterBriefTask{ID: "task-rt5-user-truth", RootID: rootID}}
	attachRouterEventUserMessage(ctx, store, brief, "msg-1")
	if brief.Trigger.UserMessage == nil || !strings.Contains(brief.Trigger.UserMessage.Body, "导出报告") {
		t.Fatalf("event brief user message = %+v", brief.Trigger.UserMessage)
	}

	// 4) 回合摘要兜底：用户诉求段非空。
	summary := relaySummaryNotice(ctx, NewActivityStore(store.db), "task-rt5-user-truth", relayPendingNotice)
	if !strings.Contains(summary, "用户诉求") || !strings.Contains(summary, "导出报告") {
		t.Fatalf("relay summary = %q", summary)
	}

	// 5) brief 背景：RecentActivities 由决策载荷补齐。
	messages, err := listRouterUserMessages(ctx, store.db, "task-rt5-user-truth")
	if err != nil || len(messages) != 1 {
		t.Fatalf("listRouterUserMessages = %v, %v", messages, err)
	}
	recent := mergeRecentActivities(nil, messages)
	if len(recent) != 1 || recent[0].ID != "msg-1" || recent[0].Role != RoleUser {
		t.Fatalf("merged recent activities = %+v", recent)
	}

	assertRuntime5NoActivityRows(t, store, "task-rt5-user-truth")
}

func TestRuntime5LegacyUserMessageRowsStayReadable(t *testing.T) {
	ctx := context.Background()
	store, _ := newRuntime5Fixture(t, "task-rt5-legacy-user")
	// 兼容旧库（只读）：旧任务的用户留言仍只在 task_activities，没有决策载荷。
	if _, err := NewActivityStore(store.db).InsertOrIgnore(ctx, &TaskActivity{
		ID: "legacy-user-1", TaskID: "task-rt5-legacy-user", Type: ActivityTypeUserComment,
		Role: RoleUser, Body: "旧库里的用户诉求", CreatedAt: time.Now().UTC().Add(-time.Hour),
	}); err != nil {
		t.Fatalf("InsertOrIgnore legacy row: %v", err)
	}
	if got := latestUserMessageBody(ctx, store, "task-rt5-legacy-user"); !strings.Contains(got, "旧库里的用户诉求") {
		t.Fatalf("latestUserMessageBody legacy = %q", got)
	}
	activity, err := NewActivityStore(store.db).PrecedingUserMessage(ctx, "task-rt5-legacy-user", time.Now().UTC().Add(time.Hour), "")
	if err != nil || activity == nil || activity.ID != "legacy-user-1" {
		t.Fatalf("PrecedingUserMessage legacy = %+v, %v", activity, err)
	}
}

// TestRuntime5CommentAttentionJourneyLeavesNoActivityRows 钉住留言队列的 G-WTQ 退役：
// 留言经新运行时的投递门入队（正文随参数走），终态后投递被 blocked，出卡落在
// task_events 的 comment_attention 事件；全程 task_activities 零行。
func TestRuntime5CommentAttentionJourneyLeavesNoActivityRows(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-rt5-comment", "run-rt5-comment", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")

	if _, err := store.DeliverRouterMessageToNodeSession(ctx, run.TaskID, "c-rt5-1", "别忘了我", build.ID, "sess-build"); err != nil {
		t.Fatalf("DeliverRouterMessageToNodeSession: %v", err)
	}
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusCancelled, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if err := store.FinishRunflowNode(ctx, build, RunflowNodeCancelled, nil, time.Now().UTC(), WorkflowEventNodeCancelled, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	if err := svc.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, build, RunflowNodeCancelled); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	events, err := store.ListEvents(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if findCommentAttentionByID(events, "wf:comment:c-rt5-1:blocked") == nil {
		t.Fatalf("events = %#v, want a blocked comment notice", events)
	}
	assertRuntime5NoActivityRows(t, store, run.TaskID)
}

func TestMergeRecentActivitiesOrdersAndDedupe(t *testing.T) {
	base := time.Now().UTC()
	legacy := []RouterBriefActivity{{ID: "act-old", Role: RoleUser, At: base.Add(-time.Hour).Format(rfc3339)}}
	messages := []routerUserMessageRecord{
		{ID: "msg-new", Body: "新留言", At: base},
		{ID: "act-old", Body: "同 ID 去重", At: base.Add(-time.Minute)},
	}
	merged := mergeRecentActivities(legacy, messages)
	if len(merged) != 2 {
		t.Fatalf("merged = %+v, want 2", merged)
	}
	if merged[0].ID != "act-old" || merged[1].ID != "msg-new" {
		t.Fatalf("merged order = %+v", merged)
	}
}

// findRouterNoteEvent 返回 ID 带给定前缀的 Router 系统说明事件（task_events）。
// task_activities 退役后，升级/暂停/取消/打断/节点管理/被拒回合/回合超时等
// 说明都落结构化事件；找不到返回 nil。
func findRouterNoteEvent(t *testing.T, store *TaskStore, taskID, idPrefix string) *TaskEvent {
	t.Helper()
	events, err := store.ListEvents(context.Background(), taskID)
	must(t, err, "ListEvents")
	for i := range events {
		if events[i].Type == TaskEventRouterNote && strings.HasPrefix(events[i].ID, idPrefix) {
			return &events[i]
		}
	}
	return nil
}

// waitRouterNoteEvent 等 Router 系统说明事件出现（说明由回落/恢复路径异步落库）。
func waitRouterNoteEvent(t *testing.T, store *TaskStore, taskID, idPrefix string) *TaskEvent {
	t.Helper()
	var notice *TaskEvent
	waitForCondition(t, func() bool {
		notice = findRouterNoteEvent(t, store, taskID, idPrefix)
		return notice != nil
	})
	return notice
}

// routerNoteBody 解出说明事件载荷里的正文。
func routerNoteBody(t *testing.T, event TaskEvent) string {
	t.Helper()
	var payload struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(event.Payload), &payload); err != nil {
		t.Fatalf("note payload %q: %v", event.Payload, err)
	}
	return payload.Body
}

// routerNoteSeverity 解出说明事件载荷里的紧急度；没带紧急度的说明返回空串。
func routerNoteSeverity(t *testing.T, event TaskEvent) string {
	t.Helper()
	var payload struct {
		Severity string `json:"severity"`
	}
	if err := json.Unmarshal([]byte(event.Payload), &payload); err != nil {
		t.Fatalf("note payload %q: %v", event.Payload, err)
	}
	return payload.Severity
}

// commentAttentionBody 解出 comment_attention 事件载荷里的正文。
func commentAttentionBody(t *testing.T, event TaskEvent) string {
	t.Helper()
	var payload struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(event.Payload), &payload); err != nil {
		t.Fatalf("comment attention payload %q: %v", event.Payload, err)
	}
	return payload.Body
}
