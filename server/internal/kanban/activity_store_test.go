package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

func TestActivityStore_InsertAndGet(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 12, 10, 0, 0, 123456789, time.UTC)
	want := &TaskActivity{
		ID:             "act-1",
		TaskID:         "task-1",
		RootID:         "root-1",
		Type:           ActivityTypeUserMessage,
		Role:           RoleUser,
		Body:           "请修复 bug",
		Author:         "alice",
		WorkflowChoice: CommentWorkflowChoiceEmpty,
		SessionKey:     "session-1",
		CreatedAt:      created,
	}
	if err := store.Insert(ctx, want); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if want.UpdatedAt.IsZero() {
		t.Fatal("Insert must set UpdatedAt when it is zero")
	}

	got, err := store.Get(ctx, "act-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TaskID != "task-1" || got.RootID != "root-1" || got.Type != ActivityTypeUserMessage {
		t.Fatalf("identity fields = %+v", got)
	}
	if got.Body != "请修复 bug" || got.Author != "alice" || got.Role != RoleUser {
		t.Fatalf("content fields = %+v", got)
	}
	if got.WorkflowChoice != CommentWorkflowChoiceEmpty || got.SessionKey != "session-1" {
		t.Fatalf("workflow fields = %+v", got)
	}
	if !got.CreatedAt.Equal(created) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, created)
	}
}

func TestActivityStore_ListOrdersByCreatedAt(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)

	// Insert out of order: List must return creation order, not insert order.
	if err := store.Insert(ctx, &TaskActivity{ID: "act-2", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, Body: "second", CreatedAt: base}); err != nil {
		t.Fatalf("Insert act-2: %v", err)
	}
	if err := store.Insert(ctx, &TaskActivity{ID: "act-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, Body: "first", CreatedAt: base.Add(-time.Hour)}); err != nil {
		t.Fatalf("Insert act-1: %v", err)
	}
	if err := store.Insert(ctx, &TaskActivity{ID: "act-x", TaskID: "task-2", Type: ActivityTypeUserMessage, Role: RoleUser, Body: "other task"}); err != nil {
		t.Fatalf("Insert act-x: %v", err)
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List len = %d, want 2", len(list))
	}
	if list[0].ID != "act-1" || list[1].ID != "act-2" {
		t.Fatalf("List order = [%s, %s], want [act-1, act-2]", list[0].ID, list[1].ID)
	}

	empty, err := store.List(ctx, "no-such-task")
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("List empty = %#v, want non-nil empty slice", empty)
	}
}

// 线上 llmux 任务 #20：回复占位在回合开始就落库，用户中途被 ask_user 提问，
// 提问卡却在时间线里沉到回复下面。卡片的位置应该按「这一轮什么时候真正说完」
// 算：已完成的回复按完成时间（updated_at）排，其余行仍按创建时间排。
func TestActivityStore_ListOrdersCompletedRepliesByCompletion(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 21, 18, 0, 0, 0, time.UTC)

	// 回复占位先创建，回合中途提问，回合结束时回复才完成。
	if err := store.Insert(ctx, &TaskActivity{
		ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
		Status: ActivityStatusCompleted, Body: "做完了", CreatedAt: base, UpdatedAt: base.Add(12 * time.Minute),
	}); err != nil {
		t.Fatalf("Insert reply-1: %v", err)
	}
	if err := store.Insert(ctx, &TaskActivity{
		ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent,
		Status: ActivityStatusCompleted, PayloadJSON: "{}", CreatedAt: base.Add(8 * time.Minute),
	}); err != nil {
		t.Fatalf("Insert question-1: %v", err)
	}
	if err := store.Insert(ctx, &TaskActivity{
		ID: "user-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser,
		Body: "开始", CreatedAt: base.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("Insert user-1: %v", err)
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := make([]string, 0, len(list))
	for _, item := range list {
		got = append(got, item.ID)
	}
	want := []string{"user-1", "question-1", "reply-1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("List order = %v, want %v", got, want)
	}
}

// 未完成的回复还是占位：它没有「完成时间」可依，必须留在创建位置，否则回合
// 进行中的时间线会在每次更新时跳动。
func TestActivityStore_ListKeepsPendingRepliesAtCreation(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 21, 18, 0, 0, 0, time.UTC)

	if err := store.Insert(ctx, &TaskActivity{
		ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
		Status: ActivityStatusPending, CreatedAt: base, UpdatedAt: base.Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("Insert reply-1: %v", err)
	}
	if err := store.Insert(ctx, &TaskActivity{
		ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent,
		PayloadJSON: "{}", CreatedAt: base.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("Insert question-1: %v", err)
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].ID != "reply-1" || list[1].ID != "question-1" {
		t.Fatalf("List = %+v, want [reply-1, question-1]", list)
	}
}

// 打开的提问卡与审批卡必须沉到时间线最底部：提问卡常常复用回合开始时的占位
// 回复（created_at 很早），按创建时间排会被同一回合后来的解释与状态行压在上面，
// 用户得上下翻找工作在哪。
func TestActivityStore_ListPinsOpenPromptsToBottom(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	for _, activity := range []*TaskActivity{
		{ID: "user-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, CreatedAt: base},
		{ID: "question-1", TaskID: "task-1", Type: ActivityTypeQuestion, Role: RoleAgent,
			Status: ActivityStatusWaitingUser, PayloadJSON: "{}", CreatedAt: base.Add(time.Minute)},
		{ID: "gate-1", TaskID: "task-1", Type: ActivityTypeHumanGate, Role: RoleAgent,
			Status: ActivityStatusWaitingUser, PayloadJSON: "{}", CreatedAt: base.Add(2 * time.Minute)},
		{ID: "event-1", TaskID: "task-1", Type: ActivityTypeSystemEvent, Role: "system",
			CreatedAt: base.Add(3 * time.Minute)},
		{ID: "reply-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
			Status: ActivityStatusCompleted, CreatedAt: base.Add(30 * time.Second),
			CompletedAt: base.Add(4 * time.Minute)},
	} {
		if err := store.Insert(ctx, activity); err != nil {
			t.Fatalf("Insert(%s): %v", activity.ID, err)
		}
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := make([]string, 0, len(list))
	for _, activity := range list {
		got = append(got, activity.ID)
	}
	want := []string{"user-1", "event-1", "reply-1", "question-1", "gate-1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("List order = %v, want %v", got, want)
	}
}

func TestActivityStore_UpdateStatus(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	created := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := store.Insert(ctx, &TaskActivity{
		ID: "act-1", TaskID: "task-1", Type: ActivityTypeAgentReply, Role: RoleAgent,
		Body: "处理中", Status: ActivityStatusPending, Summary: "keep me", CreatedAt: created,
	}); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	summary := "已完成"
	if err := store.UpdateStatus(ctx, "act-1", ActivityStatusCompleted, &summary); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	got, err := store.Get(ctx, "act-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != ActivityStatusCompleted {
		t.Fatalf("Status = %q, want %q", got.Status, ActivityStatusCompleted)
	}
	if got.Summary != "已完成" {
		t.Fatalf("Summary = %q, want 已完成", got.Summary)
	}
	if !got.UpdatedAt.After(created) {
		t.Fatalf("UpdatedAt = %v, want after %v", got.UpdatedAt, created)
	}

	// nil summary leaves the existing summary untouched.
	if err := store.UpdateStatus(ctx, "act-1", ActivityStatusRunning, nil); err != nil {
		t.Fatalf("UpdateStatus nil summary: %v", err)
	}
	got, _ = store.Get(ctx, "act-1")
	if got.Status != ActivityStatusRunning || got.Summary != "已完成" {
		t.Fatalf("after nil summary: status %q summary %q", got.Status, got.Summary)
	}

	if err := store.UpdateStatus(ctx, "act-1", "bogus", nil); !errors.Is(err, ErrInvalidActivityStatus) {
		t.Fatalf("UpdateStatus bogus = %v, want ErrInvalidActivityStatus", err)
	}
	if err := store.UpdateStatus(ctx, "missing", ActivityStatusRunning, nil); !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("UpdateStatus missing = %v, want ErrActivityNotFound", err)
	}
}

func TestActivityStore_UpdateBody(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	created := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := store.Insert(ctx, &TaskActivity{ID: "act-1", TaskID: "task-1", Type: ActivityTypeUserMessage, Role: RoleUser, Body: "old", CreatedAt: created}); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if err := store.UpdateBody(ctx, "act-1", "new body"); err != nil {
		t.Fatalf("UpdateBody: %v", err)
	}
	got, _ := store.Get(ctx, "act-1")
	if got.Body != "new body" {
		t.Fatalf("Body = %q, want new body", got.Body)
	}
	if !got.UpdatedAt.After(created) {
		t.Fatalf("UpdatedAt = %v, want after %v", got.UpdatedAt, created)
	}
	if err := store.UpdateBody(ctx, "act-1", "  "); err == nil {
		t.Fatal("UpdateBody with blank body should fail")
	}
	if err := store.UpdateBody(ctx, "missing", "x"); !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("UpdateBody missing = %v, want ErrActivityNotFound", err)
	}
}

func TestActivityStore_GetNotFound(t *testing.T) {
	store := setupActivityStore(t)
	if _, err := store.Get(context.Background(), "missing"); !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("Get missing = %v, want ErrActivityNotFound", err)
	}
}

func TestActivityStore_InsertRequiresIdentity(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	cases := []*TaskActivity{
		nil,
		{TaskID: "task-1", Type: ActivityTypeUserMessage},
		{ID: "act-1", Type: ActivityTypeUserMessage},
		{ID: "act-1", TaskID: "task-1"},
	}
	for i, in := range cases {
		if err := store.Insert(ctx, in); err == nil {
			t.Fatalf("case %d: Insert should reject missing identity fields", i)
		}
	}
}

// TestActivityStore_ConcurrentInsert is Review Focus #2: two comments submitted
// for the same task at the same time must both be stored, never lost. The store
// shares the TaskStore's single-connection pool, so writes serialize.
func TestActivityStore_ConcurrentInsert(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	const n = 10
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- store.Insert(ctx, &TaskActivity{
				ID:     fmt.Sprintf("act-%d", i),
				TaskID: "task-1",
				RootID: "root-1",
				Type:   ActivityTypeUserMessage,
				Role:   RoleUser,
				Body:   fmt.Sprintf("message %d", i),
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Insert: %v", err)
		}
	}

	list, err := store.List(ctx, "task-1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != n {
		t.Fatalf("List len = %d, want %d (concurrent inserts lost)", len(list), n)
	}
	seen := make(map[string]bool, n)
	for _, a := range list {
		seen[a.ID] = true
	}
	for i := 0; i < n; i++ {
		if !seen[fmt.Sprintf("act-%d", i)] {
			t.Fatalf("missing concurrent activity act-%d", i)
		}
	}
}

func setupActivityStore(t *testing.T) *ActivityStore {
	t.Helper()
	store, err := NewTaskStore(fs.NewRootInfo("root", "root", t.TempDir()))
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewActivityStore(store.db)
}

// 同一个 Run 会产生多类活动：Agent 占位回复、节点 unknown 的 attention、notify 的
// system_event。结算与进度回写只能认那条 agent_reply，否则会把别人的正文清掉、
// 或把状态写到告警行上（workflow_driver_test 的 attention/notify 用例依赖这点）。
func TestActivityStore_ActivityByRunIDIgnoresNonReplyRows(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	for _, activity := range []*TaskActivity{
		{ID: "reply", TaskID: "task-1", Type: ActivityTypeAgentReply, RunID: "run-1", Body: "步骤 1/2: 实现", CreatedAt: base},
		{ID: "attention", TaskID: "task-1", Type: ActivityTypeAttention, RunID: "run-1", Body: "缺字段", CreatedAt: base.Add(time.Second)},
		{ID: "notify", TaskID: "task-1", Type: ActivityTypeSystemEvent, RunID: "run-1", Body: "任务已开始", CreatedAt: base.Add(2 * time.Second)},
	} {
		if err := store.Insert(ctx, activity); err != nil {
			t.Fatalf("Insert(%s): %v", activity.ID, err)
		}
	}
	got, err := store.ActivityByRunID(ctx, "run-1")
	if err != nil {
		t.Fatalf("ActivityByRunID: %v", err)
	}
	if got.ID != "reply" {
		t.Fatalf("ActivityByRunID = %q, want the agent reply", got.ID)
	}
}

func TestActivityStore_PromptFieldsRoundTrip(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	payload := `{"questions":[{"question":"继续吗？","options":[{"label":"继续"},{"label":"停止"}]}],"agent":"claude"}`
	want := &TaskActivity{
		ID:          "q-1",
		TaskID:      "task-1",
		RootID:      "root-1",
		Type:        ActivityTypeQuestion,
		Author:      "agent",
		Role:        RoleAgent,
		Body:        "需要确认：继续吗？",
		Status:      ActivityStatusWaitingUser,
		SessionKey:  "session-1",
		ToolUseID:   "tool-1",
		PayloadJSON: payload,
	}
	if err := store.Insert(ctx, want); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	got, err := store.Get(ctx, "q-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Type != ActivityTypeQuestion || got.Status != ActivityStatusWaitingUser {
		t.Fatalf("prompt identity/status = %q/%q", got.Type, got.Status)
	}
	if got.PayloadJSON != payload {
		t.Fatalf("PayloadJSON = %q, want %q", got.PayloadJSON, payload)
	}
	if got.ToolUseID != "tool-1" {
		t.Fatalf("ToolUseID = %q, want tool-1", got.ToolUseID)
	}
	list, err := store.List(ctx, "task-1")
	if err != nil || len(list) != 1 || list[0].PayloadJSON != payload || list[0].ToolUseID != "tool-1" {
		t.Fatalf("List prompt row = %#v err=%v", list, err)
	}
}

func TestActivityStore_QuestionByToolUseID(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	for _, activity := range []*TaskActivity{
		{ID: "q-other-session", TaskID: "task-1", Type: ActivityTypeQuestion, SessionKey: "session-2", ToolUseID: "tool-1", CreatedAt: base},
		{ID: "q-other-tool", TaskID: "task-1", Type: ActivityTypeQuestion, SessionKey: "session-1", ToolUseID: "tool-2", CreatedAt: base},
		{ID: "q-1", TaskID: "task-1", Type: ActivityTypeQuestion, SessionKey: "session-1", ToolUseID: "tool-1", CreatedAt: base.Add(time.Second)},
	} {
		if err := store.Insert(ctx, activity); err != nil {
			t.Fatalf("Insert(%s): %v", activity.ID, err)
		}
	}
	got, err := store.QuestionByToolUseID(ctx, "session-1", "tool-1")
	if err != nil {
		t.Fatalf("QuestionByToolUseID: %v", err)
	}
	if got.ID != "q-1" {
		t.Fatalf("QuestionByToolUseID = %q, want q-1", got.ID)
	}
	if _, err := store.QuestionByToolUseID(ctx, "session-1", "missing"); !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("missing question err = %v, want ErrActivityNotFound", err)
	}
}

// 提醒的 severity 必须能落库再读回来：前端靠它选正文与胶囊的颜色，
// 读写任一侧漏掉这一列，warning/error 就会悄悄退回浅灰。
func TestActivityStore_SeverityRoundTrip(t *testing.T) {
	store := setupActivityStore(t)
	ctx := context.Background()
	act := &TaskActivity{
		ID: "attention-warn", TaskID: "task-1", Type: ActivityTypeAttention,
		Author: "system", Role: "system", Status: ActivityStatusCompleted,
		Severity: ActivitySeverityWarning, Body: "配额挂起额度已用完",
	}
	if err := store.Insert(ctx, act); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	got, err := store.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Severity != ActivitySeverityWarning {
		t.Fatalf("Severity = %q, want %q", got.Severity, ActivitySeverityWarning)
	}
}

// 线上字段名即新模型：TaskActivity 序列化必须发 runflow_id / node_id，
// 旧名（run_id / node_run_id / workflow_run_id）不得再出现在 JSON 里。
func TestTaskActivityWireNamesAreRunflowIDs(t *testing.T) {
	act := &TaskActivity{
		ID:            "act-wire",
		TaskID:        "task-wire",
		RootID:        "root-wire",
		Type:          ActivityTypeAgentReply,
		Status:        ActivityStatusCompleted,
		RunID:         "run-wire",
		RunflowNodeID: "nr-wire",
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}
	body, err := json.Marshal(act)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(body)
	for _, want := range []string{`"runflow_id":"run-wire"`, `"node_id":"nr-wire"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("wire payload missing %s: %s", want, text)
		}
	}
	for _, stale := range []string{`"run_id"`, `"node_run_id"`, `"workflow_run_id"`} {
		if strings.Contains(text, stale) {
			t.Fatalf("wire payload still carries old name %s: %s", stale, text)
		}
	}
}
