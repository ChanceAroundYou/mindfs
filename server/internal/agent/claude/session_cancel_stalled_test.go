package claude

import (
	"context"
	"iter"
	"testing"
	"testing/synctest"
	"time"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// noResultInterruptTransport：initialize 正常应答，interrupt 只回 ACK、不产生任何
// ResultMessage。用于模拟「CLI 空闲、interrupt 是 no-op」—— 这正是 G-XD 覆盖不到的
// 停滞子情形（2026-12-10 pc-wsl 生产数据会话：generation 已结束、CLI 无活跃回合，
// interrupt ACK 后永远没有 result）。
type noResultInterruptTransport struct {
	writes      chan claudeagent.Message
	inbound     chan claudeagent.Message
	interruptCh chan struct{}
	closed      chan struct{}
}

func newNoResultInterruptTransport() *noResultInterruptTransport {
	return &noResultInterruptTransport{
		writes:      make(chan claudeagent.Message, 16),
		inbound:     make(chan claudeagent.Message, 16),
		interruptCh: make(chan struct{}, 4),
		closed:      make(chan struct{}),
	}
}

func (f *noResultInterruptTransport) Connect(_ context.Context) error { return nil }

func (f *noResultInterruptTransport) Write(_ context.Context, msg claudeagent.Message) error {
	select {
	case f.writes <- msg:
	default:
	}
	req, ok := msg.(claudeagent.SDKControlRequest)
	if !ok {
		return nil
	}
	switch req.Request.Subtype {
	case "initialize":
		// The SDK registers the initialize waiter after Write returns.
		// Let it block on that waiter before delivering the fake ACK.
		go func() {
			synctest.Wait()
			f.push(claudeagent.SDKControlResponse{
				Type: "control_response",
				Response: claudeagent.SDKControlResponseBody{
					Subtype:   "success",
					RequestID: req.RequestID,
					Response:  map[string]any{"commands": []any{}},
				},
			})
		}()
	case "interrupt":
		// 只回 ACK，不产生 ResultMessage。复现停滞：CLI 空闲时 interrupt 是 no-op。
		f.push(claudeagent.SDKControlResponse{
			Type: "control_response",
			Response: claudeagent.SDKControlResponseBody{
				Subtype:   "success",
				RequestID: req.RequestID,
			},
		})
		select {
		case f.interruptCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (f *noResultInterruptTransport) push(msg claudeagent.Message) {
	select {
	case f.inbound <- msg:
	case <-f.closed:
	}
}

func (f *noResultInterruptTransport) ReadMessages(ctx context.Context) iter.Seq2[claudeagent.Message, error] {
	return func(yield func(claudeagent.Message, error) bool) {
		for {
			select {
			case <-ctx.Done():
				return
			case <-f.closed:
				return
			case msg := <-f.inbound:
				if !yield(msg, nil) {
					return
				}
			}
		}
	}
}

func (f *noResultInterruptTransport) EndInput() error { return nil }
func (f *noResultInterruptTransport) Close() error {
	select {
	case <-f.closed:
	default:
		close(f.closed)
	}
	return nil
}
func (f *noResultInterruptTransport) IsReady() bool { return true }

// TestCancelStalledTurnConvergesWithoutResult 是 G-XL 的主回归：generation 已结束、
// CLI 空闲时 interrupt 只 ACK、不产生 ResultMessage；回合必须在兜底超时内被收口，
// 否则 waiter 永挂、后续停止全打在同一个死 target_turn 上。
func TestCancelStalledTurnConvergesWithoutResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prev := cancelConvergeTimeout
		cancelConvergeTimeout = 80 * time.Millisecond
		t.Cleanup(func() { cancelConvergeTimeout = prev })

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

		events := make([]types.Event, 0, 8)
		s := &session{
			sessionKey: "claude-stalled",
			client:     cli,
			stream:     stream,
			onUpdate:   func(event types.Event) { events = append(events, event) },
		}

		waiter := make(chan error, 1)
		s.enqueueTurn(waiter)

		// 驱动真实取消入口：CancelCurrentTurn 武装 + interrupt ACK + 兜底武装。
		go func() { _ = s.CancelCurrentTurn() }()
		select {
		case <-fake.interruptCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("CancelCurrentTurn never issued interrupt")
		}

		// 关键断言：ACK 已发、无 result 产生；兜底必须在有限时间内收口 waiter。
		select {
		case err := <-waiter:
			if !isTurnCanceledError(err) {
				t.Fatalf("waiter err = %v, want turn canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("stalled turn did not converge after interrupt ACK with no result (G-XL)")
		}
	})
}
