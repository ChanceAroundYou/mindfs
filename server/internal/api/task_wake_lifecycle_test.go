package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// pollLCTW 在截止时间内轮询 fn，直到为 true；超时返回最后一次结果。
// 所有等待都带截止条件，不用裸 sleep 赌时序。
func pollLCTW(t *testing.T, timeout, interval time.Duration, fn func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(interval)
	}
	return fn()
}

// TestLCTaskWakeLifecycle 走真实 AppContext.StartTaskWakes 循环、普通受管建卡、
// 真实 Service.Complete/Fail 的服务触发，以及本地假 ACP，验证任务唤醒的完整生命周期：
//
//	忙时两个终态任务合并成一次唤醒、原回合结束后才真正投递、退出重开凭持久回执不重复。
//
// 不手调 deliverTaskWake / sweepTaskWake，不手工喂投递，不碰线上设备。
// 若真实循环在忙时合并、回合结束补投或重启幂等上有缺陷，本测试以最小触发条件失败；
// 生产修复归主控，本用例只交付失败测试与触发路径。
func TestLCTaskWakeLifecycle(t *testing.T) {
	t.Setenv("MINDFS_TASK_DB_DIR", t.TempDir())
	app, root, m := newWindowTestApp(t)

	parentCtx, parentCancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer parentCancel()

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("MINDFS_TEST_DELIVERY_COUNTER", counter)
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{
		Name: "delivery-test", Command: binary, Protocol: agent.ProtocolACP,
		Args: []string{"-test.run=^TestDeliveryACPHelper$", "--", counter},
	}}})
	defer app.Agents.CloseAll()

	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	app.Kanban = kanban.NewService(app)
	// Complete/Fail 提交后经 Runner.TaskUpdated → signalTaskWake 真实驱动循环。
	app.Kanban.SetRunner(app)

	chat, err := m.Create(parentCtx, session.CreateInput{
		Type: session.TypeChat, Agent: "delivery-test", Name: "Control",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := agentgw.CallerIdentity{
		Role: agentgw.RoleChat, UserID: "acct", SessionKey: chat.Key, RootID: root,
	}
	h := &HTTPHandler{AppContext: app}

	// 循环先启动（与生产一致），建卡响应才会带 wake_subscription。
	hub := app.GetSessionStreamHub()
	loop1Ctx, cancelLoop1 := context.WithCancel(parentCtx)
	defer cancelLoop1()
	app.StartTaskWakes(loop1Ctx)

	createTask := func() string {
		t.Helper()
		// body 里的 session_key 是故意的诱饵：真实派发目标只取自调用方身份。
		body := `{"root_id":"` + root + `","wake":{"session_key":"wrong"}}`
		req := httptest.NewRequest("POST", "/api/tasks", strings.NewReader(body))
		req = req.WithContext(context.WithValue(parentCtx, sessionCallerKey{}, id))
		rec := httptest.NewRecorder()
		h.handleKanbanTaskCreate(rec, req)

		var d kanban.TaskDetail
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil || d.Task.ID == "" {
			t.Fatalf("建卡失败 code=%d body=%s", rec.Code, rec.Body.String())
		}
		var receipt struct {
			Wake string `json:"wake_subscription"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || receipt.Wake != "waiting" {
			t.Fatalf("缺少唤醒订阅回执: err=%v wake=%q body=%s", err, receipt.Wake, rec.Body.String())
		}
		return d.Task.ID
	}

	taskA := createTask()
	taskB := createTask()

	readCounter := func() string {
		data, err := os.ReadFile(counter)
		if err != nil {
			return ""
		}
		return string(data)
	}
	countTaskEvents := func(mgr *session.Manager) (int, *session.Exchange) {
		cur, err := mgr.Get(parentCtx, chat.Key, 0)
		if err != nil || cur == nil {
			return 0, nil
		}
		n := 0
		var first *session.Exchange
		for i := range cur.Exchanges {
			ex := &cur.Exchanges[i]
			if ex.Sender != nil && ex.Sender.FromRole == "task_event" {
				n++
				if first == nil {
					first = ex
				}
			}
		}
		return n, first
	}

	// 模拟原回合仍在进行：hub 处于 Active，真实 deliver 应判忙并把唤醒重置回 pending。
	hub.SetPendingReply(root, chat.Key, "Control")

	// 真实服务触发：A 成功、B 失败。两次 TaskUpdated 信号在 cap=1 的通道上合并。
	if _, err := app.Kanban.Complete(parentCtx, kanban.MoveInput{
		RootID: root, TaskID: taskA, Reason: "done",
	}); err != nil {
		t.Fatalf("Complete A: %v", err)
	}
	if _, err := app.Kanban.Fail(parentCtx, kanban.MoveInput{
		RootID: root, TaskID: taskB, Reason: "boom",
	}); err != nil {
		t.Fatalf("Fail B: %v", err)
	}

	// 忙时截止窗口：信号去抖 + 忙轮询会在数秒内发生；这段时间绝不能向 ACP 发 prompt，
	// 也不能落下 task_event 回合。若忙等失效，prompt 会在窗口内提前出现并立即判红。
	busyDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(busyDeadline) {
		if s := readCounter(); s != "" {
			t.Fatalf("原回合进行中不应唤醒，却已输入 ACP %q 次", s)
		}
		if n, _ := countTaskEvents(m); n != 0 {
			t.Fatalf("原回合进行中不应有 task_event 回合，实际 %d", n)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// 原回合结束：清掉忙状态。ClearSessionPending 不发信号，补投走真实低频补扫
	// （启动即扫 + 30s 兜底），因此这里给足截止时间，不手调 sweep/deliver。
	hub.ClearSessionPending(chat.Key, "")

	// 两个终态任务的唤醒必须合并成唯一一次 ACP 输入：counter 恰好一个 "1"。
	if !pollLCTW(t, 80*time.Second, 300*time.Millisecond, func() bool {
		return readCounter() == "1"
	}) {
		t.Fatalf("回合结束后未收到合并唤醒，ACP 输入计数=%q（期望恰好 1）", readCounter())
	}

	// 恰好一个 task_event 新回合，且会话/来源信封正确。
	var ev *session.Exchange
	if !pollLCTW(t, 15*time.Second, 200*time.Millisecond, func() bool {
		n, first := countTaskEvents(m)
		if n == 1 && first != nil && first.RequestID != "" {
			ev = first
			return true
		}
		return false
	}) {
		n, _ := countTaskEvents(m)
		t.Fatalf("期望恰好 1 个带 request_id 的 task_event 回合，实际 %d", n)
	}
	if ev.Sender == nil ||
		ev.Sender.FromRole != "task_event" ||
		ev.Sender.FromNode != "local" ||
		ev.Sender.FromRootID != root {
		t.Fatalf("task_event 来源信封错误: %+v", ev.Sender)
	}

	// 合并后的通知正文必须同时覆盖两个任务与各自终态事件。
	blocks, err := m.ReadBlocks(parentCtx, chat.Key)
	if err != nil {
		t.Fatalf("ReadBlocks: %v", err)
	}
	var text strings.Builder
	for _, bk := range blocks {
		text.WriteString(bk.Text)
		text.WriteString("\n")
	}
	body := text.String()
	for _, want := range []string{
		"[MINDFS_TASK_EVENT]",
		taskA,
		taskB,
		"event=success",
		"event=task_failed",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("合并唤醒正文缺少 %q；正文=%s", want, body)
		}
	}

	// 持久投递回执：ui:<requestID> 必须 completed，作为重启幂等的权威依据。
	requestID := ev.RequestID
	deliveryID := uiDeliveryID(requestID)
	if !pollLCTW(t, 15*time.Second, 200*time.Millisecond, func() bool {
		rec, found, gerr := m.GetDelivery(parentCtx, chat.Key, deliveryID)
		return gerr == nil && found && rec.State == session.DeliveryStateCompleted
	}) {
		rec, found, gerr := m.GetDelivery(parentCtx, chat.Key, deliveryID)
		t.Fatalf("投递回执未完成: id=%s found=%v state=%v err=%v",
			deliveryID, found, rec.State, gerr)
	}

	// ── 退出重开：停掉第一个循环，用同一 Dirs/任务库/会话库起第二个 AppContext。──
	cancelLoop1()

	app2 := &AppContext{Dirs: app.Dirs}
	app2.Agents = app.Agents
	app2.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	app2.Kanban = kanban.NewService(app2)
	app2.Kanban.SetRunner(app2)

	loop2Ctx, cancelLoop2 := context.WithCancel(parentCtx)
	defer cancelLoop2()
	app2.StartTaskWakes(loop2Ctx)

	app2Mgr, err := app2.GetSessionManager(root)
	if err != nil {
		t.Fatalf("app2 GetSessionManager: %v", err)
	}

	// 重开稳定窗口：启动即扫会立刻走一遍持久等待。已完成回执必须幂等，
	// 不得再产生 ACP 输入、不得出现第二个 task_event 回合，回执仍为 completed。
	restartDeadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(restartDeadline) {
		if s := readCounter(); s != "1" {
			t.Fatalf("退出重开后重复唤醒，ACP 输入计数=%q（应保持 1）", s)
		}
		if n, _ := countTaskEvents(app2Mgr); n != 1 {
			t.Fatalf("退出重开后 task_event 回合数变为 %d（应保持 1）", n)
		}
		rec, found, gerr := app2Mgr.GetDelivery(parentCtx, chat.Key, deliveryID)
		if gerr != nil || !found || rec.State != session.DeliveryStateCompleted {
			t.Fatalf("退出重开后回执状态异常: found=%v state=%v err=%v",
				found, rec.State, gerr)
		}
		time.Sleep(300 * time.Millisecond)
	}
}
