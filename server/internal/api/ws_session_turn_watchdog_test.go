package api

import (
	"context"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// 「会话已完成却仍显示运行中」的空闲看门狗（2026-11-25）。
//
// 行为判据：回合期间长时间没有任何 OnUpdate → 取消回合 ctx（Prompt 由 SDK 的 ctx
// 分支唤醒并给 agent 发 cancel）；有更新就不许取消；正常收尾后看门狗必须退出。

func TestSessionTurnWatchdogCancelsStalledTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		watchSessionTurnIdle(ctx, cancel, tracker, 20*time.Millisecond, 5*time.Millisecond, "root", "key", "req", done, nil)
		close(finished)
	}()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("空闲超过阈值后回合 ctx 没有被取消")
	}
	<-finished
}

func TestSessionTurnWatchdogKeepsActiveTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	done := make(chan struct{})
	go watchSessionTurnIdle(ctx, cancel, tracker, 200*time.Millisecond, 5*time.Millisecond, "root", "key", "req", done, nil)

	// 持续有更新：每次都在阈值内刷新 lastActivity。
	for i := 0; i < 20; i++ {
		tracker.Begin()
		tracker.End()
		time.Sleep(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Fatal("活跃回合被看门狗误杀")
		default:
		}
	}
	close(done)
}

func TestSessionTurnWatchdogStopsWhenTurnEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		watchSessionTurnIdle(ctx, cancel, tracker, time.Hour, 5*time.Millisecond, "root", "key", "req", done, nil)
		close(finished)
	}()
	close(done)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("回合收尾后看门狗没有退出")
	}
	if ctx.Err() != nil {
		t.Fatal("正常收尾不得取消回合 ctx")
	}
}

// ask 在等用户回答时没有事件流是常态，不是「僵死」。此时取消回合会把仍可作答的
// 提问卡关掉，留下一个前端 Closed、后端还在等答复的会话（2026-11-30 用户反馈）。
func TestSessionTurnWatchdogDoesNotCancelWhileAskWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	tracker.SetWaitingForUser(true)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		watchSessionTurnIdle(ctx, cancel, tracker, 20*time.Millisecond, 5*time.Millisecond, "root", "key", "req", done, nil)
		close(finished)
	}()

	select {
	case <-ctx.Done():
		t.Fatal("ask 等待用户期间，空闲看门狗不得取消回合")
	case <-time.After(150 * time.Millisecond):
	}
	close(done)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("回合收尾后看门狗没有退出")
	}
	if ctx.Err() != nil {
		t.Fatal("ask 等待期间不得被取消")
	}
}

// 需求 4：只有「hub 仍认为在等答案」才豁免空闲计时。用户已提交答案（hub 已清
// awaiting）、但 tool terminal 丢失导致 tracker 仍停在 waiting 时，不得无限豁免；
// 超时即走既有取消收口 —— 故障收敛不被「正常等待」的豁免永久阻塞。
func TestSessionTurnWatchdogConvergesWhenAnswerAlreadySubmitted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	tracker.SetWaitingForUser(true)            // tracker 仍停留在等待
	notWaiting := func() bool { return false } // 但 hub 已清 awaiting（答案已提交）
	done := make(chan struct{})
	go watchSessionTurnIdle(ctx, cancel, tracker, 20*time.Millisecond, 5*time.Millisecond, "root", "key", "req", done, notWaiting)

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("答案已提交但 tool terminal 丢失时，看门狗被无限豁免、故障永不收敛")
	}
}

// 对照：tracker 等待且 hub 也确认真在等答案时，仍必须豁免（正常等待不误杀）。
func TestSessionTurnWatchdogExemptsWhenHubStillAwaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	tracker.SetWaitingForUser(true)
	stillWaiting := func() bool { return true }
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		watchSessionTurnIdle(ctx, cancel, tracker, 20*time.Millisecond, 5*time.Millisecond, "root", "key", "req", done, stillWaiting)
		close(finished)
	}()

	select {
	case <-ctx.Done():
		t.Fatal("hub 仍确认在等答案时，看门狗不得取消回合")
	case <-time.After(150 * time.Millisecond):
	}
	close(done)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("回合收尾后看门狗没有退出")
	}
}

func TestTurnUpdateTrackerWaitingForUser(t *testing.T) {
	tracker := newTurnUpdateTracker()
	if tracker.WaitingForUser() {
		t.Fatal("新回合不应处于等用户回答状态")
	}
	tracker.SetWaitingForUser(true)
	if !tracker.WaitingForUser() {
		t.Fatal("SetWaitingForUser(true) 未生效")
	}
	tracker.SetWaitingForUser(false)
	if tracker.WaitingForUser() {
		t.Fatal("SetWaitingForUser(false) 未生效")
	}
}

func TestNoteAskUserForIdleWatch(t *testing.T) {
	tracker := newTurnUpdateTracker()
	ask := agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{Kind: agenttypes.ToolKindAskUser, Status: "running"},
	}
	noteAskUserForIdleWatch(tracker, ask)
	if !tracker.WaitingForUser() {
		t.Fatal("running 的 ask_user 必须让看门狗停手")
	}

	other := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{Kind: agenttypes.ToolKindExecute, Status: "running"},
	}
	noteAskUserForIdleWatch(tracker, other)
	if !tracker.WaitingForUser() {
		t.Fatal("非 ask 工具不得清掉等待标记")
	}

	done := agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{Kind: agenttypes.ToolKindAskUser, Status: "complete"},
	}
	noteAskUserForIdleWatch(tracker, done)
	if tracker.WaitingForUser() {
		t.Fatal("ask 收口后必须恢复空闲计时")
	}
}
