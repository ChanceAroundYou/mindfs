package claude

import (
	"context"
	"strings"
	"testing"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"

	types "mindfs/server/internal/agent/types"
)

func newSteerTestSession(t *testing.T) (*session, *fakeCLITransport) {
	t.Helper()
	fake := newFakeCLITransport()
	cli, err := claudeagent.NewClient(
		claudeagent.WithTransport(fake),
		claudeagent.WithModel("test-model"),
	)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	stream, err := cli.Stream(ctx)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	go func() {
		for range stream.Messages() {
		}
	}()
	return &session{sessionKey: "claude-steer", client: cli, stream: stream}, fake
}

func TestSteerRequiresStreamAndActiveTurn(t *testing.T) {
	if (&session{}).SupportsSteer() {
		t.Fatal("无 stream 的会话不应声明支持 steer")
	}
	s, fake := newSteerTestSession(t)
	if !s.SupportsSteer() {
		t.Fatal("有 stream 的会话应声明支持 steer")
	}
	receipt, err := s.Steer(context.Background(), "claude-steer", "请立即停止")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if receipt != types.SteerReceiptRejected {
		t.Fatalf("空闲回合上的 steer 应被拒绝，得到 %q", receipt)
	}
	deadline := time.After(100 * time.Millisecond)
	for {
		select {
		case msg := <-fake.writes:
			if _, ok := msg.(claudeagent.UserMessage); ok {
				t.Fatal("被拒绝的 steer 不应写入用户消息")
			}
		case <-deadline:
			return
		}
	}
}

func TestSteerInjectsIntoActiveTurn(t *testing.T) {
	s, fake := newSteerTestSession(t)
	s.turnMu.Lock()
	s.turns = append(s.turns, make(chan error, 1))
	s.turnMu.Unlock()

	receipt, err := s.Steer(context.Background(), "claude-steer", "  不要继续这一步  ")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if receipt != types.SteerReceiptSent {
		t.Fatalf("活动回合上的 steer 应返回 sent，得到 %q", receipt)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("steer 消息没有写入 CLI")
		case msg := <-fake.writes:
			user, ok := msg.(claudeagent.UserMessage)
			if !ok || len(user.Message.Content) == 0 {
				continue
			}
			if !strings.Contains(user.Message.Content[0].Text, "不要继续这一步") {
				t.Fatalf("写入内容不符: %+v", user.Message.Content)
			}
			return
		}
	}
}
