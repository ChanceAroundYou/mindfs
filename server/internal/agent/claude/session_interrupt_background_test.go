package claude

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// InterruptBackgroundTurn 只发 interrupt，不武装 turnInterrupted、不武装看门狗。
//
// 被停的是 CLI 自发代次（task-notification / 后台子代理回执），没有 MindFS
// waiter 可收口；一旦武装，取消标志会留给下一个不相干的 result，下一轮用户回合
// 里的任意一条非边界 result 都会被误判成「已取消」而提前收口。
func TestInterruptBackgroundTurnDoesNotArmTurnInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newNoResultInterruptTransport()
		cli, err := claudeagent.NewClient(
			claudeagent.WithTransport(fake),
			claudeagent.WithModel("test-model"),
		)
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		t.Cleanup(func() { _ = cli.Close() })

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		stream, err := cli.Stream(ctx)
		if err != nil {
			t.Fatalf("stream: %v", err)
		}

		s := &session{
			sessionKey: "claude-bg-interrupt",
			client:     cli,
			stream:     stream,
		}

		if err := s.InterruptBackgroundTurn(); err != nil {
			t.Fatalf("InterruptBackgroundTurn: %v", err)
		}
		select {
		case <-fake.interruptCh:
		case <-time.After(2 * time.Second):
			t.Fatal("InterruptBackgroundTurn never issued interrupt")
		}

		s.turnMu.Lock()
		armed := s.turnInterrupted
		s.turnMu.Unlock()
		if armed {
			t.Fatal("没有 waiter 时不得武装 turnInterrupted（会污染下一轮收口）")
		}
	})
}
