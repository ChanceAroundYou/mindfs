package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/notifyscript"
	"mindfs/server/internal/session"
	"mindfs/server/internal/webpush"
)

// captureNotifyScript 用真实 notifyscript.Service 把每条通知落到文件：
// 走的是生产路径（EndSessionTurn → shouldNotifySessionDone → 载荷构造 → 脚本），
// 比单独测 shouldNotifySessionDone 更能证明「这一轮到底有没有发出去」。
func captureNotifyScript(t *testing.T) (string, *notifyscript.Service) {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "notifications.jsonl")
	script := filepath.Join(dir, "capture.sh")
	body := "#!/bin/sh\ncat >> \"$MINDFS_NOTIFY_OUT\"\nprintf '\\n' >> \"$MINDFS_NOTIFY_OUT\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	t.Setenv("MINDFS_NOTIFY_OUT", out)
	return out, notifyscript.NewService(notifyscript.Config{Script: script, Timeout: 5 * time.Second})
}

func waitNotificationLines(t *testing.T, path string, want int) []notify.Payload {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var payloads []notify.Payload
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			payloads = payloads[:0]
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				var payload notify.Payload
				if err := json.Unmarshal([]byte(line), &payload); err != nil {
					t.Fatalf("notify payload is not JSON: %v (%s)", err, line)
				}
				payloads = append(payloads, payload)
			}
			if len(payloads) >= want {
				return payloads
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return payloads
}

// startTopLevelTurn 走顶层用户留言的入口：这条 pending 不是子会话，完成时应当提醒。
func startTopLevelTurn(app *AppContext, rootID, sessionKey, title, content, turnID string) string {
	return app.BroadcastSessionUserMessageAt(rootID, sessionKey, session.TypeChat, title, "claude", "model", "Model", "mode", "effort", "fast", false, content, time.Now().UTC(), 1, turnID)
}

func appendPendingSummary(app *AppContext, sessionKey, summary string) {
	app.GetSessionStreamHub().AppendReplyEvent(sessionKey, StreamEvent{
		Type: "message_chunk",
		Data: agenttypes.MessageChunk{Content: summary},
	})
}

func TestEndSessionTurnSilentCompletionStaysQuiet(t *testing.T) {
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-silent")
	out, service := captureNotifyScript(t)
	app.Notify = service
	turnID := startTopLevelTurn(app, rootID, sessionKey, "任务节点", "跑一个节点", "user-silent")
	appendPendingSummary(app, sessionKey, "内部步骤跑完了")
	app.MarkPendingCompletionSilent(rootID, sessionKey, turnID)
	app.EndSessionTurn(rootID, sessionKey, "req-silent", turnID)
	time.Sleep(300 * time.Millisecond)
	if got := readNotificationLines(t, out); len(got) != 0 {
		t.Fatalf("内部步骤不应发外部完成提醒: %+v", got)
	}
}

func TestEndSessionTurnSubSessionStaysQuiet(t *testing.T) {
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-sub")
	out, service := captureNotifyScript(t)
	app.Notify = service
	appendPendingSummary(app, sessionKey, "子任务跑完了")
	turnID := app.SetSessionPendingReply(rootID, sessionKey, "子任务", "mindfs-sub")
	app.EndSessionTurn(rootID, sessionKey, "req-sub", turnID)
	time.Sleep(300 * time.Millisecond)
	if got := readNotificationLines(t, out); len(got) != 0 {
		t.Fatalf("子会话不应发外部完成提醒: %+v", got)
	}
}

// readNotificationLines 只读一次、不等待：用来断言「过一会儿也没有新通知」。
func readNotificationLines(t *testing.T, path string) []notify.Payload {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var payloads []notify.Payload
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var payload notify.Payload
		if err := json.Unmarshal([]byte(line), &payload); err != nil {
			t.Fatalf("notify payload is not JSON: %v (%s)", err, line)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

// TestEndSessionTurnRepeatedDoneStaysQuiet 钉住「同一轮的第二次收尾必须彻底静默」。
//
// 现场（2026-11-22 11:53:53，wsl 的 llm-deploy 一轮）：子代理各自先由
// OnSubAgentTurnFinished 收尾，pending 被 ClearSessionPending 整条删掉；回合结束时
// executeWorkflowTurn 的 defer 又逐个再收一次 —— 第二次拿到的是**零值快照**，
// SubSession / SilentCompletion 全变成 false，闸门放行，桌面 PWA 一次收到 4 条
// 「子会话标题 · 完成」。完成账本有 RootID 守卫（所以轮询侧看不见），Web Push 没有。
func TestEndSessionTurnRepeatedDoneStaysQuiet(t *testing.T) {
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-repeat")
	out, service := captureNotifyScript(t)
	app.Notify = service
	turnID := startTopLevelTurn(app, rootID, sessionKey, "主会话", "普通留言", "user-main-repeat")
	appendPendingSummary(app, sessionKey, "主会话跑完了")
	app.EndSessionTurn(rootID, sessionKey, "req-normal", turnID)
	app.EndSessionTurn(rootID, sessionKey, "req-normal", turnID)
	time.Sleep(300 * time.Millisecond)
	if got := readNotificationLines(t, out); len(got) != 0 {
		t.Fatalf("回合完成与重放均不应发送完成提醒: %+v", got)
	}
}

// TestEndSessionTurnWithoutPendingStaysQuiet 钉住「没有 pending 的收尾不得凭空推一条」。
//
// 这类调用连回合标题都没有，只能回落到会话库里的名字 —— 正是截图里那条
// 「Implement shared prompt expansion core · 完成」的来源。
func TestEndSessionTurnWithoutPendingStaysQuiet(t *testing.T) {
	app, rootID, sessionKey := newTaskQuestionTestApp(t, "task-nopending")
	out, service := captureNotifyScript(t)
	app.Notify = service

	app.EndSessionTurn(rootID, sessionKey, "", "")
	time.Sleep(300 * time.Millisecond)
	if payloads := readNotificationLines(t, out); len(payloads) != 0 {
		t.Fatalf("没有 pending 的收尾不应发通知，实际 %+v", payloads)
	}
}

func TestEndSessionTurnNotificationBodyIsPlainText(t *testing.T) {
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type: "session.ask_user", Summary: "结果：\n```go\nfmt.Println(\"x\")\n```\n**结论** 已写入 `main.go`\n- 第一项",
	})
	for _, marker := range []string{"```", "**", "`", "- "} {
		if strings.Contains(payload.Body, marker) {
			t.Fatalf("正文仍含 Markdown 标记 %q: %q", marker, payload.Body)
		}
	}
	if !strings.Contains(payload.Body, "fmt.Println") || !strings.Contains(payload.Body, "第一项") {
		t.Fatalf("正文丢失内容: %q", payload.Body)
	}
}

func TestEndSessionTurnNotificationKeepsTailWhenTooLong(t *testing.T) {
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type: "session.ask_user", Summary: strings.Repeat("前", notify.BodyMaxRunes+50) + "最后一句",
	})
	if !strings.HasPrefix(payload.Body, "...") || !strings.HasSuffix(payload.Body, "最后一句") {
		t.Fatalf("正文应按尾部截断: %q", payload.Body)
	}
	if n := len([]rune(payload.Body)); n > notify.BodyMaxRunes+3 {
		t.Fatalf("正文长度 = %d，超过上限", n)
	}
}

func TestTaskTerminalCompletionEntersLedgerOnce(t *testing.T) {
	app := &AppContext{}
	detail := kanban.TaskDetail{Task: kanban.Task{
		ID: "task-1", RootID: "root-1", TaskNumber: 7, Name: "看板任务",
		Status: kanban.StatusSuccess,
	}}
	app.TaskUpdated("root-1", detail)
	app.TaskUpdated("root-1", detail) // 同一终态重复刷新不能再次提醒

	items, _, _ := app.GetSessionStreamHub().CompletionsSince(0)
	if len(items) != 1 {
		t.Fatalf("任务终态账本行数 = %d，want 1", len(items))
	}
	if items[0].Kind != "task:success" || items[0].SessionKey != "task:task-1" {
		t.Fatalf("任务终态行 = %+v", items[0])
	}
	if items[0].SessionTitle != "看板任务" {
		t.Fatalf("任务标题 = %q", items[0].SessionTitle)
	}
}

// TestNotificationConsistencyReproPath 重放用户报的现场路径：同一子会话被续聊后收尾，
// 以及看板任务进入终态。两条都经过真实 HTTP 补发载荷与真实通知脚本，而不是只读内存态。
func TestNotificationConsistencyReproPath(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	out, service := captureNotifyScript(t)
	app.Notify = service

	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatalf("session manager: %v", err)
	}
	child, err := manager.Create(context.Background(), session.CreateInput{
		Key: "repro-child", Type: session.TypeChat, Name: "子代理续轮会话",
		ParentSessionKey: "repro-parent",
	})
	if err != nil {
		t.Fatalf("create child session: %v", err)
	}

	// 现场里这批会话首轮由子代理 attach；用户续聊走顶层入口，原来会丢掉 SubSession。
	turnID := startTopLevelTurn(app, rootID, child.Key, "子代理续轮", "继续", "repro-child-turn")
	appendPendingSummary(app, child.Key, "子代理续轮跑完了")
	app.EndSessionTurn(rootID, child.Key, "req-repro-child", turnID)

	app.TaskUpdated(rootID, kanban.TaskDetail{Task: kanban.Task{
		ID: "repro-task", RootID: rootID, TaskNumber: 7, Name: "复现任务",
		Status: kanban.StatusSuccess, ResultSummary: "复现完成",
	}})

	handler := &HTTPHandler{AppContext: app}
	recorder := httptest.NewRecorder()
	handler.handleReplyingSessions(recorder, httptest.NewRequest(http.MethodGet,
		"/api/replying-sessions?completed_since=0", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d", recorder.Code)
	}
	var response struct {
		Completed []struct {
			SessionKey   string `json:"sessionKey"`
			SessionTitle string `json:"sessionTitle"`
			SubSession   bool   `json:"subSession"`
			Kind         string `json:"kind"`
		} `json:"completed"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var childRow, taskRow bool
	for _, row := range response.Completed {
		if row.SessionKey == child.Key {
			childRow = row.SubSession
		}
		if row.SessionKey == "task:repro-task" && row.Kind == "task:success" {
			taskRow = row.SessionTitle == "复现任务"
		}
	}
	if !childRow {
		t.Fatalf("续轮子会话的完成账本行没有 subSession：%s", recorder.Body.String())
	}
	if !taskRow {
		t.Fatalf("任务终态没有独立账本行：%s", recorder.Body.String())
	}

	time.Sleep(300 * time.Millisecond)
	if payloads := readNotificationLines(t, out); len(payloads) != 0 {
		t.Fatalf("会话与任务成功均不应发外部完成提醒: %+v", payloads)
	}
}
func TestExternalNotificationKeepsOnlyActionableReminders(t *testing.T) {
	cases := []struct {
		kind string
		want bool
	}{
		{kind: "session.done", want: false},
		{kind: "task.done", want: false},
		{kind: "task.cancelled", want: false},
		{kind: "scheduled.done", want: false},
		{kind: "task.failed", want: true},
		{kind: "scheduled.failed", want: true},
		{kind: "session.ask_user", want: true},
		{kind: "approval.waiting", want: true},
		{kind: "unknown", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			if got := shouldNotifyExternally(notify.Payload{Type: tc.kind}); got != tc.want {
				t.Fatalf("shouldNotifyExternally(%q) = %v, want %v", tc.kind, got, tc.want)
			}
		})
	}
}

func TestNotificationRoutingPreservesActionablePushAndSuppressesCompletion(t *testing.T) {
	received := make(chan string, 8)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message webpush.RelayRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Errorf("decode relay: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- message.Payload.Type
		w.WriteHeader(http.StatusNoContent)
	}))
	defer relay.Close()
	service := webpush.NewService(webpush.Config{}, webpush.NewStoreAt(t.TempDir()))
	if err := service.SetRelayURL(relay.URL); err != nil {
		t.Fatal(err)
	}
	app := &AppContext{WebPush: service}
	for _, kind := range []string{"session.done", "task.done", "task.cancelled", "scheduled.done", "session.ask_user", "approval.waiting", "scheduled.failed"} {
		app.notifyPayload(context.Background(), "event-"+kind, notify.Payload{Type: kind})
	}
	got := map[string]bool{}
	for len(got) < 3 {
		select {
		case kind := <-received:
			got[kind] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("expected actionable notifications; got %v", got)
		}
	}
	for _, kind := range []string{"session.ask_user", "approval.waiting", "scheduled.failed"} {
		if !got[kind] {
			t.Fatalf("missing %q in %v", kind, got)
		}
	}
	select {
	case kind := <-received:
		t.Fatalf("unexpected notification %q", kind)
	case <-time.After(300 * time.Millisecond):
	}
}
