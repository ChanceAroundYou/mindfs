package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// hygieneTestRegistry 给 Service 提供可选的 SessionHygiene 能力；其余接口由
// commandTestRegistry 的零值方法兜住（这些用例不碰它们）。
type hygieneTestRegistry struct {
	commandTestRegistry
	tracker *HygieneTracker
}

func (r *hygieneTestRegistry) SessionHygiene() *HygieneTracker { return r.tracker }

func newHygieneTestService(tracker *HygieneTracker) *Service {
	return &Service{Registry: &hygieneTestRegistry{tracker: tracker}}
}

// T3：压缩成功后不能把上一次「没有收到压缩事件」的失败说明留在界面上，
// 否则用户看到自动重发前的成功压缩仍以为没生效，会再去手动重发。
func TestMarkCompactedClearsStaleCompactError(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	tracker.FinishCompact("root", "chat", "harness 没有报告压缩事件，这次压缩没有生效")
	before := tracker.Snapshot("root", "chat", "claude", 1000, 200000)
	if before.CompactError == "" {
		t.Fatal("前置条件失败：FinishCompact 应留下 compact_error")
	}

	tracker.MarkCompacted("root", "chat")
	after := tracker.Snapshot("root", "chat", "claude", 1000, 200000)
	if after.CompactError != "" {
		t.Fatalf("压缩成功后仍残留旧错误：%q", after.CompactError)
	}
	if after.AutoFailed {
		t.Fatal("压缩成功后 auto_failed 仍为真")
	}
}

// 只有真正带本地压缩能力的 harness 才允许收 /compact：原生两家的通路写死在
// 适配器里；ACP 这类由 agent 通过 available_commands_update 自报 compact。
func TestHygieneAutoCompactSupportedHarnesses(t *testing.T) {
	native := map[string]bool{
		"claude":    true,
		"codex":     true,
		" Codex ":   true,
		"codex-acp": false,
		"shell":     false,
		"":          false,
	}
	for harness, want := range native {
		if got := nativeCompactHarness(harness); got != want {
			t.Fatalf("nativeCompactHarness(%q) = %v, want %v", harness, got, want)
		}
	}

	withCompact := agent.Status{Commands: []agenttypes.CommandInfo{{Name: "compact"}}}
	withoutCompact := agent.Status{Commands: []agenttypes.CommandInfo{{Name: "goal"}}}
	cases := []struct {
		name    string
		harness string
		status  agent.Status
		known   bool
		want    bool
	}{
		{"antigravity advertises compact", "antigravity", withCompact, true, true},
		{"antigravity advertises Compact", "antigravity", agent.Status{Commands: []agenttypes.CommandInfo{{Name: " Compact "}}}, true, true},
		{"antigravity without compact", "antigravity", withoutCompact, true, false},
		{"antigravity unknown status", "antigravity", agent.Status{}, false, false},
		{"native without status", "codex", agent.Status{}, false, true},
		{"other acp advertises compact", "dsh", withCompact, true, true},
	}
	for _, tc := range cases {
		if got := compactSupported(tc.harness, tc.status, tc.known); got != tc.want {
			t.Fatalf("%s: compactSupported(%q) = %v, want %v", tc.name, tc.harness, got, tc.want)
		}
	}
}

// Router / command / view 会话没有可压的对话上下文，也不该被提示。
func TestHygieneAppliesOnlyToChatSessions(t *testing.T) {
	cases := []struct {
		name    string
		current *session.Session
		want    bool
	}{
		{"nil", nil, false},
		{"chat", &session.Session{Type: session.TypeChat}, true},
		{"legacy empty type", &session.Session{}, true},
		{"command", &session.Session{Type: session.TypeCommand}, false},
		{"router", &session.Session{Type: session.TypeRouter}, false},
		{"view", &session.Session{Type: session.TypeView}, false},
	}
	for _, tc := range cases {
		if got := hygieneAppliesToSession(tc.current); got != tc.want {
			t.Fatalf("%s: applies = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHygieneEventResetsLongSession(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	seedActive(tracker, "root", "s1", 3)
	newHygieneTestService(tracker).markHygieneCompacted(SendMessageInput{RootID: "root", Key: "s1", hygieneCompact: true})
	if v := tracker.Snapshot("root", "s1", "claude", 200000, 200000); v.ActiveSeconds != 0 || v.State != HygieneStateNotice {
		t.Fatalf("harness compaction must reset active time: %+v", v)
	}
}

func TestHygieneAutoCompactMarksFailureWithoutCompactEvent(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	service := newHygieneTestService(tracker)
	seedActive(tracker, "root", "s1", 3)
	sent := 0
	service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
		sent++
		if !in.hygieneCompact || in.Content != hygieneCompactCommand || in.Agent != "claude" {
			t.Fatalf("unexpected auto compact input: %+v", in)
		}
		return nil
	}

	service.runHygieneAutoCompact(SendMessageInput{RootID: "root", Key: "s1", Agent: "claude"})
	if sent != 1 {
		t.Fatalf("send count = %d, want 1", sent)
	}
	if !tracker.Snapshot("root", "s1", "claude", 200000, 200000).AutoFailed {
		t.Fatal("missing compact event must mark auto_failed")
	}
}

func TestHygieneAutoCompactMarksFailureOnSendError(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	service := newHygieneTestService(tracker)
	seedActive(tracker, "root", "s1", 3)
	service.hygieneSend = func(context.Context, SendMessageInput) error {
		return errors.New("agent unavailable")
	}

	service.runHygieneAutoCompact(SendMessageInput{RootID: "root", Key: "s1", Agent: "claude"})
	if !tracker.Snapshot("root", "s1", "claude", 200000, 200000).AutoFailed {
		t.Fatal("send error must mark auto_failed")
	}
}

func TestHygieneAutoCompactTreatsStreamErrorAfterCompactEventAsSuccess(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	service := newHygieneTestService(tracker)
	seedActive(tracker, "root", "s1", 3)
	service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
		if in.onCompactSeen == nil {
			t.Fatal("auto compact turn must install onCompactSeen")
		}
		in.onCompactSeen()
		return errors.New("codex response stream ended unexpectedly")
	}

	service.runHygieneAutoCompact(SendMessageInput{RootID: "root", Key: "s1", Agent: "claude"})
	view := tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if view.AutoFailed || view.CompactError != "" {
		t.Fatalf("compaction completed before stream error was reported as failure: %+v", view)
	}
}

func TestHygieneAutoCompactSucceedsWhenCompactEventArrives(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	service := newHygieneTestService(tracker)
	seedActive(tracker, "root", "s1", 3)
	service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
		if in.onCompactSeen == nil {
			t.Fatal("auto compact turn must install onCompactSeen")
		}
		in.onCompactSeen()
		return nil
	}

	service.runHygieneAutoCompact(SendMessageInput{RootID: "root", Key: "s1", Agent: "claude"})
	if tracker.Snapshot("root", "s1", "claude", 200000, 200000).AutoFailed {
		t.Fatal("successful compact reported as failure")
	}
}

// 手动入口：不支持的会话必须明确报错，绝不把 /compact 发给没有该命令的 agent。
func TestCompactSessionRejectsUnsupportedSessions(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	tracker := NewHygieneTracker(hygieneConfig())
	service := &Service{Registry: &hygieneTestRegistry{
		commandTestRegistry: commandTestRegistry{root: root, manager: manager},
		tracker:             tracker,
	}}

	command, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeCommand, Name: "cmd"})
	if err != nil {
		t.Fatalf("create command session: %v", err)
	}
	if err := service.CompactSession(context.Background(), GetSessionContextSavingInput{RootID: root.ID, Key: command.Key}); err == nil {
		t.Fatal("command session was allowed to compact")
	}

	other, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "antigravity", Name: "chat"})
	if err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	if err := service.CompactSession(context.Background(), GetSessionContextSavingInput{RootID: root.ID, Key: other.Key}); err == nil {
		t.Fatal("harness without a local compaction command was allowed")
	}
}

// 手动入口对支持的会话：请求立刻返回，压缩回合在空闲后由后台发出。
func TestCompactSessionSchedulesAutoCompactTurn(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	tracker := NewHygieneTracker(hygieneConfig())
	service := &Service{Registry: &hygieneTestRegistry{
		commandTestRegistry: commandTestRegistry{root: root, manager: manager},
		tracker:             tracker,
	}}
	got := make(chan SendMessageInput, 1)
	service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
		got <- in
		return nil
	}

	created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "chat"})
	if err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	if err := service.CompactSession(context.Background(), GetSessionContextSavingInput{RootID: root.ID, Key: created.Key}); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	select {
	case in := <-got:
		if in.Content != hygieneCompactCommand || !in.hygieneCompact || in.Key != created.Key {
			t.Fatalf("unexpected compact turn: %+v", in)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("auto compact turn was never sent")
	}
}

func TestManualCompactPendingFollowsTheRealTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sendErr error
		wantErr bool
	}{
		{name: "success"},
		{name: "failure", sendErr: errors.New("codex thread error: access token expired"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldGrace := hygieneCompactGrace
			hygieneCompactGrace = 20 * time.Millisecond
			t.Cleanup(func() { hygieneCompactGrace = oldGrace })
			rootDir := t.TempDir()
			root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
			manager := session.NewManager(root)
			tracker := NewHygieneTracker(hygieneConfig())
			service := &Service{Registry: &hygieneTestRegistry{
				commandTestRegistry: commandTestRegistry{root: root, manager: manager},
				tracker:             tracker,
			}}
			started := make(chan struct{})
			// 暂停模拟回合至 pending 核对完成，避免快速回执抢先清除状态。
			release := make(chan struct{})
			defer close(release)
			service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
				if in.onCompactSeen == nil {
					t.Fatal("compact turn must install onCompactSeen")
				}
				close(started)
				<-release
				if tc.sendErr == nil {
					in.onCompactSeen()
				}
				return tc.sendErr
			}
			created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "chat"})
			if err != nil {
				t.Fatalf("create chat session: %v", err)
			}
			if err := service.CompactSession(context.Background(), GetSessionContextSavingInput{RootID: root.ID, Key: created.Key}); err != nil {
				t.Fatalf("CompactSession: %v", err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("compact turn was never sent")
			}
			if !tracker.Snapshot(root.ID, created.Key, "claude", 200000, 200000).CompactPending {
				t.Fatal("manual compact was accepted but never shown as pending")
			}
			release <- struct{}{}
			deadline := time.Now().Add(5 * time.Second)
			view := tracker.Snapshot(root.ID, created.Key, "claude", 200000, 200000)
			for view.CompactPending && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				view = tracker.Snapshot(root.ID, created.Key, "claude", 200000, 200000)
			}
			if view.CompactPending {
				t.Fatal("compact stayed pending after the turn finished")
			}
			if tc.wantErr && (view.CompactError == "" || !view.AutoFailed) {
				t.Fatalf("failed compact was not reported: %+v", view)
			}
			if !tc.wantErr && (view.CompactError != "" || view.AutoFailed) {
				t.Fatalf("successful compact was reported as failure: %+v", view)
			}
		})
	}
}

// Codex 的 compacted 事件会晚于流结束到达。事件晚到不等于压缩失败：错误分支
// 必须等一个宽限窗口，否则成功的压缩会被记成 error 并停掉后续自动重试。
func TestCompactEventArrivingAfterStreamErrorIsSuccess(t *testing.T) {
	oldGrace := hygieneCompactGrace
	hygieneCompactGrace = 300 * time.Millisecond
	t.Cleanup(func() { hygieneCompactGrace = oldGrace })

	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	tracker := NewHygieneTracker(hygieneConfig())
	service := &Service{Registry: &hygieneTestRegistry{
		commandTestRegistry: commandTestRegistry{root: root, manager: manager},
		tracker:             tracker,
	}}
	service.hygieneSend = func(_ context.Context, in SendMessageInput) error {
		if in.onCompactSeen == nil {
			t.Fatal("compact turn must install onCompactSeen")
		}
		time.AfterFunc(40*time.Millisecond, in.onCompactSeen)
		return errors.New("stream ended unexpectedly")
	}
	created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "chat"})
	if err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	if err := service.CompactSession(context.Background(), GetSessionContextSavingInput{RootID: root.ID, Key: created.Key}); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	view := tracker.Snapshot(root.ID, created.Key, "codex", 200000, 200000)
	for view.CompactPending && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		view = tracker.Snapshot(root.ID, created.Key, "codex", 200000, 200000)
	}
	if view.CompactPending {
		t.Fatal("compact stayed pending after the late event")
	}
	if view.CompactError != "" || view.AutoFailed {
		t.Fatalf("late compact event was reported as failure: %+v", view)
	}
}

func TestHygieneHighWaterOnlyHints(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	service := newHygieneTestService(tracker)
	seedActive(tracker, "root", "s1", 3)
	for i := 0; i < 12; i++ {
		in := SendMessageInput{RootID: "root", Key: "s1", Agent: "claude", Content: "继续"}
		current := &session.Session{Type: session.TypeChat, AgentCtxSeq: map[string]int{"claude": 0}}
		if err := service.finishSendTurn(in, current, nil, agenttypes.ContextWindow{TotalTokens: 190000, ModelContextWindow: 200000}); err != nil {
			t.Fatal(err)
		}
		view := tracker.Snapshot("root", "s1", "claude", 190000, 200000)
		if view.State != HygieneStateHint || view.TurnsUntilAutoCompact != -1 || view.AutoCompactDue || view.CompactPending {
			t.Fatalf("turn %d: high water must only hint: %+v", i+1, view)
		}
	}
}

func TestHygieneRecoveryFailureClearsOnlyAfterFreshLowUsage(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	seedActive(tracker, "root", "s1", 3)
	tracker.MarkAutoFailed("root", "s1")
	tracker.MarkContextStale("root", "s1")
	s := newHygieneTestService(tracker)
	in := SendMessageInput{RootID: "root", Key: "s1", Agent: "claude", Content: "继续"}
	current := &session.Session{Type: session.TypeChat, AgentCtxSeq: map[string]int{"claude": 0}}
	for i, tokens := range []int{1000, 190000, 1000} {
		if i == 1 {
			tracker.ClearContextStale("root", "s1")
		}
		if err := s.finishSendTurn(in, current, nil, agenttypes.ContextWindow{TotalTokens: tokens, ModelContextWindow: 200000}); err != nil {
			t.Fatal(err)
		}
		if v := tracker.Snapshot("root", "s1", "claude", tokens, 200000); v.AutoFailed != (i < 2) || v.CompactPending {
			t.Fatalf("step %d: %+v", i, v)
		}
	}
}
