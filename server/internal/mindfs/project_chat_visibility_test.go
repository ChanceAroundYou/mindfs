package mindfs

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The browser regression consumes this exact read projection, with a fixed
// display clock. Only the isolated inbox and answer ledger are populated.
func TestProjectChatVisibility(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "proj_chat")
	const body = "请为当前任务 task_id=task_demo 提出工作流。\n#297 核对项目对话和任务详情，检查移动端长消息及回合归属。\n" +
		"分别核对启动、执行、复核与完成记录。保留任务原文、审批入口和结果，使用独立工作树。\n" +
		"执行配置\n{\n  \"agent\": \"codex\",\n  \"model\": \"demo-model\",\n  \"effort\": \"high\",\n  \"review\": true\n}"
	const auto = "**#297 工作流已启动，确认正在执行**\n\n- 执行模型 codex demo-model\n- 复核 独立复核\n- Run ID `run_demo_297`"
	post := func(source, timeline, text string) ProjectDialogMessage {
		t.Helper()
		return f.post(t, ProjectDialogMessageInput{Origin: ProjectDialogOriginUser, Source: source, Timeline: timeline, Body: text})
	}
	user := post("workspace", "project-main", "请总结 #297 的核对结果。")
	main, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	store := f.rs.taskStore()
	answer := func(m ProjectDialogMessage, text string) {
		t.Helper()
		id := projectDialogInboxRequestID(m.ID)
		target := ProjectInboxTarget{RootID: f.root, ProjectID: main.ProjectID, SessionKey: main.SessionKey, BindingVersion: main.Revision}
		if _, ok, err := store.ProjectInbox().Consume(ctx, ProjectInboxConsume{RequestID: id, TurnID: id, Target: target}); err != nil || !ok {
			t.Fatalf("consume %s: %v", id, err)
		}
		if err := commitProjectDialogAnswer(ctx, store, m, text); err != nil {
			t.Fatal(err)
		}
	}
	page := func(before int64) []WorkspaceExchange {
		t.Helper()
		rows, _, err := f.svc.WorkspaceHistory(ctx, main, before)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	answer(user, "已核对任务记录。附件已保留，复核结果可在任务详情查看。")
	pilot := post("pilot", "task-task_demo", body)
	if pending := page(0); len(pending) != 1 || pending[0].ID != user.ID {
		t.Errorf("handoff flashed before its reply: %d rows", len(pending))
	}
	answer(pilot, auto)
	rows := page(0)
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("CHAT_FIXTURE=%s", raw)
	if len(rows) != 1 || rows[0].ID != user.ID || rows[0].Answer == "" {
		t.Errorf("expected only the direct exchange, got %d", len(rows))
	}
	// The management reads must retain both the handoff and its own answer.
	all, err := f.svc.ProjectDialogMessages(ctx, f.root, main.ProjectID, main.ContextKey)
	if err != nil || len(all) != 2 || all[1].ID != pilot.ID || all[1].Body != body {
		t.Fatal(all, err)
	}
	result, err := f.svc.ProjectDialogResult(ctx, main, pilot.ID)
	if err != nil || result.Body != auto || result.ReplyID != "answer:"+pilot.ID {
		t.Fatal(result, err)
	}
	same := post("workspace", "project-main", body)
	f.post(t, lcDeltaEvent("运行日志", "evt", "event", "task_wake", "task_wake"))
	other := post("task:task_b", "task-instruction", body)
	answer(other, "内部回执")
	answer(same, auto)
	legacy := post("", "", "存量原文")
	rows = page(0)
	if len(rows) != 3 || rows[1].ID != same.ID || rows[1].Body != body || rows[1].Answer != auto || rows[2].ID != legacy.ID {
		t.Fatalf("identical text with distinct parent turns: %+v", rows)
	}
	raw, err = json.Marshal(rows[:2])
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DIRECT_FIXTURE=%s", raw)
	for i := 0; i < 30; i++ {
		post("pilot", "task-task_demo", fmt.Sprint(i))
	}
	for i := 0; i < 30; i++ {
		post("desktop", "main", fmt.Sprint(i))
	}
	for i := 0; i < 30; i++ {
		post("pilot", "task-task_b", fmt.Sprint(i))
	}
	rows = page(0)
	if len(rows) != 30 || rows[0].Body != "0" || rows[29].Body != "29" || rows[0].Sequence != legacy.Sequence+31 {
		t.Fatal("wrong head", rows)
	}
	answer(legacy, "跨页答复")
	older := page(rows[0].Sequence)
	if len(older) != 3 || older[2].ID != legacy.ID || older[2].Answer != "跨页答复" {
		t.Fatal("wrong history", older)
	}
}

func TestWorkspaceChatCursor(t *testing.T) {
	f := newLCDeltaFixture(t, "proj_cursor")
	ctx := t.Context()
	first := f.post(t, lcDeltaUser("first", "first", "r1", "main"))
	main, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	for i := 1; i <= 30; i++ {
		f.post(t, ProjectDialogMessageInput{Source: "desktop", Body: fmt.Sprint(i)})
	}
	head, err := f.svc.WorkspaceChatPage(ctx, main, 0)
	if err != nil || len(head.Messages) != 30 || head.NextBefore != first.Sequence+1 {
		t.Fatal(head, err)
	}
	last, err := f.svc.WorkspaceChatPage(ctx, main, head.NextBefore)
	if err != nil || len(last.Messages) != 1 || last.Messages[0].ID != first.ID || last.NextBefore != 0 {
		t.Fatal(last, err)
	}
	exact, err := f.svc.WorkspaceChatPage(ctx, main, head.Messages[29].Sequence)
	if err != nil || len(exact.Messages) != 30 || exact.NextBefore != 0 {
		t.Fatal(exact, err)
	}
}
