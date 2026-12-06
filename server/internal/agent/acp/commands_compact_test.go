package acp

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/agent/conformance"
	types "mindfs/server/internal/agent/types"

	acp "github.com/coder/acp-go-sdk"
)

func newCommandTestProcess() (*Process, *sessionState) {
	state := &sessionState{ID: "acp-1"}
	proc := &Process{
		agentName:    "antigravity",
		sessions:     map[string]*sessionState{"s1": state},
		sessionsByID: map[string]*sessionState{"acp-1": state},
	}
	return proc, state
}

// 探测会话没有 OnUpdate：旧顺序会在 handler==nil 时提前返回，命令通知被整个丢掉。
// 这里钉住「状态缓存与订阅者无关」。
func TestSessionUpdateCachesCommandsWithoutHandler(t *testing.T) {
	proc, _ := newCommandTestProcess()
	client := &mindfsClient{proc: proc}

	err := client.SessionUpdate(context.Background(), acp.SessionNotification{
		SessionId: "acp-1",
		Update: acp.SessionUpdate{
			AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
				AvailableCommands: []acp.AvailableCommand{
					{Name: "compact"},
					{Name: "goal"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("SessionUpdate: %v", err)
	}
	if got := proc.SessionCommands("s1"); len(got) != 2 {
		t.Fatalf("session commands = %+v, want 2 entries", got)
	}
	proc.mu.RLock()
	procCommands := len(proc.commands)
	proc.mu.RUnlock()
	if procCommands != 2 {
		t.Fatalf("process commands = %d, want 2", procCommands)
	}
	if !proc.getSessionByKey("s1").advertisesCommand(" Compact ") {
		t.Fatal("advertised compact not recognized case-insensitively")
	}
}

// 命令表是 session/new 之后异步送到的；ListCommands 必须等到第一份通知，
// 而不是把「还没到」当成「没有」。
func TestWaitSessionCommandsWakesOnFirstUpdate(t *testing.T) {
	proc, _ := newCommandTestProcess()
	client := &mindfsClient{proc: proc}

	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = client.SessionUpdate(context.Background(), acp.SessionNotification{
			SessionId: "acp-1",
			Update: acp.SessionUpdate{
				AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
					AvailableCommands: []acp.AvailableCommand{{Name: "compact"}},
				},
			},
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	proc.WaitSessionCommands(ctx, "s1")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("wait took %v, want wake on first update", elapsed)
	}
	if got := proc.SessionCommands("s1"); len(got) != 1 || got[0].Name != "compact" {
		t.Fatalf("session commands = %+v, want compact", got)
	}
}

// 广告空表同样算「通知已到」：不能为合规但无内置命令的 ACP agent 白等满窗口。
func TestSetCommandsEmptyAlsoReleasesWait(t *testing.T) {
	state := &sessionState{ID: "acp-1"}
	state.setCommands(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	state.waitCommands(ctx, 10*time.Second)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("empty advertisement did not release wait: %v", elapsed)
	}
}

func TestIsCompactSlashCommand(t *testing.T) {
	cases := map[string]bool{
		"/compact":          true,
		"  /COMPACT  ":      true,
		"/compact now":      true,
		"/compact\n":        true,
		"/compaction":       false,
		"compact":           false,
		"/compact-related":  false,
		"/plan":             false,
		"/compact\t extra ": true,
	}
	for input, want := range cases {
		if got := isCompactSlashCommand(input); got != want {
			t.Fatalf("isCompactSlashCommand(%q) = %v, want %v", input, got, want)
		}
	}
}

// ACP 自己补发的 compact 事件必须与 claude/codex 共用同一份跨 harness 契约。
func TestACPCompactEventMatchesContract(t *testing.T) {
	notice := types.CompactNotice{ID: "acp-compact-1", Status: "complete"}
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypeCompact,
		SessionID: "acp-1",
		Notice:    &notice,
	}, nil)

	if event.Type != types.EventTypeCompact {
		t.Fatalf("event type = %q, want %q", event.Type, types.EventTypeCompact)
	}
	if _, ok := event.Data.(types.CompactNotice); !ok {
		t.Fatalf("compact payload = %T, want types.CompactNotice", event.Data)
	}
	if err := conformance.CompactContract.Matches(string(event.Type), event.Data); err != nil {
		t.Fatalf("compact event violates cross-harness contract: %v", err)
	}
}
