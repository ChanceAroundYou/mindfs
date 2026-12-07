package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// 批次 2（Scope: G-WP）：worker 原文不得进入任务流。直连回合只展示转述
// （压缩器输出）；压缩前是结构化兜底，压缩失败是结构化报错。原文只留在会话转录。

// directRawMarker 是埋进 worker 原文的唯一字符串：它出现在活动行/任务行上就是泄漏。
const directRawMarker = "WORKER-RAW-MARKER-9f1c"

// directStubExecutor 是直连回合的执行端口：把固定文本当成 Agent 输出。
type directStubExecutor struct {
	out string
	err error
}

func (e directStubExecutor) RunDirectActivity(context.Context, Task, string) (string, error) {
	return e.out, e.err
}

// callsSnapshot 让断言在后台 goroutine 已退出后仍能安全读调用记录。
func (c *stubCompressor) callsSnapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

// directSummaryFixture 准备一条直连回合需要的活动行与装配好的双端服务：
// ActivityService 负责跑回合，Service 负责压缩落地。
func directSummaryFixture(t *testing.T, compressor SummaryCompressor) (*activityServiceFixture, *Service, *TaskActivity) {
	t.Helper()
	ctx := context.Background()
	f := setupActivityService(t)
	svc := NewService(testRoots{root: f.root})
	svc.SetSummaryCompressor(compressor)
	f.service.SetTurnTracker(&svc.activityTurns)
	f.service.SetReplySummarizer(svc.scheduleDirectReplySummaryCompression)

	user := &TaskActivity{
		ID: "act-user", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeUserMessage, Role: "user", Body: "把这三处改掉", Status: ActivityStatusCompleted,
		CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	act := &TaskActivity{
		ID: "act-reply", TaskID: "task-1", RootID: f.root.ID,
		Type: ActivityTypeAgentReply, Role: "agent", Status: ActivityStatusPending,
		ReplyToID: user.ID, Purpose: "reply", Ordinal: 1,
		CreatedAt: time.Now().UTC(),
	}
	for _, row := range []*TaskActivity{user, act} {
		if err := f.service.activities.Insert(ctx, row); err != nil {
			t.Fatalf("insert %s: %v", row.ID, err)
		}
	}
	return f, svc, act
}

func longDirectReply() string {
	return directRawMarker + "，" + strings.Repeat("已改完三处并重跑门禁：ws.go 的分发改成 goroutine 派发，", 20)
}

func runDirectTurn(t *testing.T, f *activityServiceFixture, svc *Service, act *TaskActivity, raw string) *TaskActivity {
	t.Helper()
	ctx := context.Background()
	f.service.SetDirectExecutor(directStubExecutor{out: raw})
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	f.service.executeDirectActivity(ctx, act, task, "把这三处改掉", "")
	if err := svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatalf("WaitActivityTurnsIdle: %v", err)
	}
	stored, err := f.service.activities.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("Get activity: %v", err)
	}
	return stored
}

func assertNoRawText(t *testing.T, label, text string) {
	t.Helper()
	if strings.Contains(text, directRawMarker) {
		t.Fatalf("%s leaked worker raw text: %q", label, text)
	}
}

// 直连回合完成后：正文为空，活动行与任务行展示压缩后的转述。
func TestDirectReplyShowsCompressedRelay(t *testing.T) {
	ctx := context.Background()
	raw := longDirectReply()
	compressor := &stubCompressor{out: "三处已改完，门禁全绿。"}
	f, svc, act := directSummaryFixture(t, compressor)

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Status != ActivityStatusCompleted {
		t.Fatalf("status = %q, want completed", stored.Status)
	}
	if stored.Body != "" {
		t.Fatalf("body = %q, want empty (raw text must stay in the transcript)", stored.Body)
	}
	if stored.Summary != compressor.out {
		t.Fatalf("activity summary = %q, want the relay", stored.Summary)
	}
	assertNoRawText(t, "activity summary", stored.Summary)

	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask after: %v", err)
	}
	if task.ResultSummary != compressor.out {
		t.Fatalf("task result summary = %q, want the relay", task.ResultSummary)
	}
	prompts := compressor.callsSnapshot()
	if len(prompts) != 1 || !strings.Contains(prompts[0], "直连对话") {
		t.Fatalf("compressor prompts = %d, want one direct-turn prompt", len(prompts))
	}
}

// 短回复（≤ relayIdentityMaxRunes）原样返回就是转述：不需要为了「像摘要」而改写。
func TestDirectShortReplyAcceptedAsRelay(t *testing.T) {
	raw := "好的，已处理。"
	compressor := &stubCompressor{out: raw}
	f, svc, act := directSummaryFixture(t, compressor)

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Body != "" {
		t.Fatalf("body = %q, want empty", stored.Body)
	}
	if stored.Summary != raw {
		t.Fatalf("summary = %q, want the short reply accepted verbatim", stored.Summary)
	}
}

// 压缩明确失败：活动行与任务行都换成结构化报错，指向会话转录，且不含原文。
func TestDirectCompressionFailureShowsStructuredNotice(t *testing.T) {
	ctx := context.Background()
	raw := longDirectReply()
	compressor := &stubCompressor{err: errors.New("model unavailable")}
	f, svc, act := directSummaryFixture(t, compressor)

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Status != ActivityStatusCompleted {
		t.Fatalf("status = %q, want completed", stored.Status)
	}
	if stored.Body != "" {
		t.Fatalf("body = %q, want empty", stored.Body)
	}
	if !strings.Contains(stored.Summary, "转述摘要生成失败") || !strings.Contains(stored.Summary, "会话转录") {
		t.Fatalf("summary = %q, want the structured failure notice", stored.Summary)
	}
	assertNoRawText(t, "activity summary", stored.Summary)

	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if !strings.Contains(task.ResultSummary, "转述摘要生成失败") {
		t.Fatalf("task result summary = %q, want the structured failure notice", task.ResultSummary)
	}
	assertNoRawText(t, "task result summary", task.ResultSummary)
}

// 长原文被原样回显不算压缩：拒绝落地，按失败处理，绝不借压缩器把原文送回任务流。
func TestDirectCompressionRejectsLongEcho(t *testing.T) {
	raw := longDirectReply()
	compressor := &stubCompressor{out: raw}
	f, svc, act := directSummaryFixture(t, compressor)

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Body != "" {
		t.Fatalf("body = %q, want empty", stored.Body)
	}
	if strings.Contains(stored.Summary, directRawMarker) {
		t.Fatalf("activity summary leaked worker raw text: %q", stored.Summary)
	}
	if !strings.Contains(stored.Summary, "转述摘要生成失败") {
		t.Fatalf("summary = %q, want the structured failure notice", stored.Summary)
	}
}

// 没有压缩器时不能把原文摊开：保留「尚未生成」兜底，原文只在会话转录里。
func TestDirectReplyWithoutCompressorKeepsNotice(t *testing.T) {
	raw := longDirectReply()
	f, svc, act := directSummaryFixture(t, nil)

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Body != "" {
		t.Fatalf("body = %q, want empty", stored.Body)
	}
	if !strings.Contains(stored.Summary, "转述摘要尚未生成") || !strings.Contains(stored.Summary, "会话转录") {
		t.Fatalf("summary = %q, want the pending notice", stored.Summary)
	}
	assertNoRawText(t, "activity summary", stored.Summary)
}

// Router 已经用 purpose=summary 写过转述：直连收尾只推进状态，不覆盖正文。
func TestDirectReplyKeepsRouterAuthoredRelay(t *testing.T) {
	ctx := context.Background()
	raw := longDirectReply()
	compressor := &stubCompressor{out: "不该出现的压缩结果"}
	f, svc, act := directSummaryFixture(t, compressor)
	if err := f.service.activities.SetRouteFields(ctx, act.ID, "rdec-direct", "", "summary", 1); err != nil {
		t.Fatalf("SetRouteFields: %v", err)
	}
	if err := f.service.activities.UpdateBody(ctx, act.ID, "Router 的转述正文"); err != nil {
		t.Fatalf("UpdateBody: %v", err)
	}

	stored := runDirectTurn(t, f, svc, act, raw)
	if stored.Body != "Router 的转述正文" {
		t.Fatalf("body = %q, want Router relay kept", stored.Body)
	}
	if stored.Summary != "" {
		t.Fatalf("summary = %q, want empty so the Router body stays visible", stored.Summary)
	}
	if n := compressor.callCount(); n != 0 {
		t.Fatalf("compressor called %d times, want 0 when Router already relayed", n)
	}
}
