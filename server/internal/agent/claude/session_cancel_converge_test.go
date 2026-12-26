package claude

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"

	"mindfs/server/internal/agent/types"
)

// 回归：用户点停止后，被取消的那一代 ResultMessage 必须收口当前回合 —— 无论它的
// origin 是什么。
//
// 现象（2026-12-09 pc-wsl 实测，会话 1796463636-06369d748a24）：停止请求全部到达
// worker，CancelCurrentTurn 被调用且返回 nil，interrupt 在 CLI 侧生效（转录写入
// [Request interrupted by user]），但同一秒服务端收到 result.ignored
// origin="task-notification" —— 被 2026-10-27 白名单（G-KG）忽略，回合 100 的 waiter
// 永远不收口，pending 灯常亮，后续每次 cancel 都打在同一个死目标上（停止不掉）。
//
// 根因：CancelCurrentTurn 只在 stream.Interrupt **成功后**才 markTurnInterrupted()。
// interrupt 的 ACK 与被中断 generation 的 ResultMessage 走 SDK 的两条不同通道
// （pendingReqs channel vs msgCh），到达顺序不确定 —— ResultMessage 先到时
// turnInterrupted 还没武装，handleResultMessage 的「已武装则收口」分支拿不到标志，
// result 被当幽灵忽略，回合永不收口。
//
// 修复：取消决定做出时立刻武装 turnInterrupted（在发 interrupt 之前）。武装是一次性、
// 被消费即清除；边界 result（human/channel/peer/coordinator）仍走正常 completeTurn，
// 不清掉与 G-KG 白名单的边界。

// 取消已武装时，非边界 origin 的 ResultMessage 收口当前回合，waiter 收到 turn canceled。
// 这是修复前会失败的用例：旧实现只在 interrupt 成功后才武装，这里直接武装模拟
// 「取消决定已做出」，旧代码同样能收口 —— 所以真正钉住竞态的是下一个用例。
func TestCanceledTurnConvergesOnNonBoundaryResult(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	s.markTurnInterrupted()
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "error_during_execution",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)

	err := assertTurnCompleted(t, waiter)
	if err == nil || err.Error() != "turn canceled" {
		t.Fatalf("turn err = %v, want turn canceled", err)
	}
	if hasMessageDone(*events) {
		t.Fatalf("canceled turn must not emit message_done")
	}
	// 武装标志必须被消费掉，不残留到下一轮。
	s.turnMu.Lock()
	armed := s.turnInterrupted
	s.turnMu.Unlock()
	if armed {
		t.Fatalf("turnInterrupted still armed after convergence")
	}
}

// fakeCLITransport 是一个可脚本化的假 CLI（claudeagent.Transport 的测试实现）。
// 它重放 2026-12-09 pc-wsl 实测的生产竞态顺序：收到 interrupt 控制请求后，
// **先**推被中断 generation 的 ResultMessage（origin=task-notification），
// **后**推 interrupt 的 ACK —— 这正是旧代码收不到标志的顺序。
type fakeCLITransport struct {
	inbound chan claudeagent.Message // 假 CLI 推给 SDK 的消息
	writes  chan claudeagent.Message // SDK 写给假 CLI 的消息（断言用）
	closed  chan struct{}
	once    sync.Once
	ready   atomic.Bool
}

func newFakeCLITransport() *fakeCLITransport {
	return &fakeCLITransport{
		inbound: make(chan claudeagent.Message, 16),
		writes:  make(chan claudeagent.Message, 16),
		closed:  make(chan struct{}),
	}
}

func (f *fakeCLITransport) Connect(context.Context) error {
	f.ready.Store(true)
	return nil
}

func (f *fakeCLITransport) Write(_ context.Context, msg claudeagent.Message) error {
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
		// SDK 在 Write 返回后注册响应通道。模拟独立 CLI 的异步握手，
		// 不在 Write 栈内抢先回包。interrupt 的竞态顺序保持原样。
		time.AfterFunc(5*time.Millisecond, func() {
			f.push(claudeagent.SDKControlResponse{
				Type: "control_response",
				Response: claudeagent.SDKControlResponseBody{
					Subtype:   "success",
					RequestID: req.RequestID,
					Response:  map[string]interface{}{},
				},
			})
		})
	case "interrupt":
		// 生产竞态顺序：result 先到，ACK 后到。
		f.push(claudeagent.ResultMessage{
			Subtype: "error_during_execution",
			Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
		})
		f.push(claudeagent.SDKControlResponse{
			Type: "control_response",
			Response: claudeagent.SDKControlResponseBody{
				Subtype:   "success",
				RequestID: req.RequestID,
			},
		})
	}
	return nil
}

func (f *fakeCLITransport) push(msg claudeagent.Message) {
	select {
	case f.inbound <- msg:
	case <-f.closed:
	}
}

func (f *fakeCLITransport) ReadMessages(ctx context.Context) iter.Seq2[claudeagent.Message, error] {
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

func (f *fakeCLITransport) EndInput() error { return nil }

func (f *fakeCLITransport) Close() error {
	f.once.Do(func() {
		f.ready.Store(false)
		close(f.closed)
	})
	return nil
}

func (f *fakeCLITransport) IsReady() bool { return f.ready.Load() }

// 竞态本体：驱动**真实的 CancelCurrentTurn**（经 SDK 的 Stream.Interrupt →
// sendSDKControlRequest），假 CLI 按生产顺序先推 result（origin=task-notification）、
// 后推 interrupt ACK。修复前 turnInterrupted 未武装 → result 被忽略 → 回合不收口
// （停止不掉）；修复后取消即武装 → 这条 result 收口回合。
func TestCancelArmsBeforeInterruptACKRace(t *testing.T) {
	fake := newFakeCLITransport()
	client, err := claudeagent.NewClient(
		claudeagent.WithTransport(fake),
		claudeagent.WithModel("test-model"),
	)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, err := client.Stream(ctx)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}

	s, _ := newResultTestSession()
	s.client = client
	s.stream = stream
	t.Cleanup(func() { _ = s.Close() })

	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	go s.consumeMessages()

	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatalf("CancelCurrentTurn: %v", err)
	}

	// 假 CLI 确实收到了 interrupt —— 证明测试驱动的是真实取消路径。
	sawInterrupt := false
drain:
	for {
		select {
		case msg := <-fake.writes:
			if req, ok := msg.(claudeagent.SDKControlRequest); ok && req.Request.Subtype == "interrupt" {
				sawInterrupt = true
			}
		default:
			break drain
		}
	}
	if !sawInterrupt {
		t.Fatalf("interrupt control request never reached the fake CLI")
	}

	err = assertTurnCompleted(t, waiter)
	if err == nil || err.Error() != "turn canceled" {
		t.Fatalf("turn err = %v, want turn canceled", err)
	}
	s.turnMu.Lock()
	armed := s.turnInterrupted
	s.turnMu.Unlock()
	if armed {
		t.Fatalf("turnInterrupted still armed after convergence")
	}
}

// 武装只消费一次：取消收口后，下一条非边界通知 result 不得再吃掉新回合的 waiter
// （不回退 G-KG 的幽灵回合问题）。
func TestCancelArmingConsumedOnceDoesNotRegressGhostTurn(t *testing.T) {
	s, _ := newResultTestSession()
	canceled := make(chan error, 1)
	s.enqueueTurn(canceled)

	s.markTurnInterrupted()
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "error_during_execution",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)
	if err := assertTurnCompleted(t, canceled); err == nil || err.Error() != "turn canceled" {
		t.Fatalf("first turn err = %v, want turn canceled", err)
	}

	// 新回合入列；之后到达的非边界通知 result 必须被忽略，不吃掉它。
	next := make(chan error, 1)
	s.enqueueTurn(next)
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)
	assertTurnStillRunning(t, next)
}

// 边界 result（human）仍走正常收口，取消武装不影响它的语义。
func TestCancelArmingDoesNotAffectBoundaryResult(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	s.markTurnInterrupted()
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindHuman},
	}, nil)

	if err := assertTurnCompleted(t, waiter); err != nil {
		t.Fatalf("boundary turn err = %v, want nil", err)
	}
	if !hasMessageDone(*events) {
		t.Fatalf("boundary turn must emit message_done")
	}
}

var _ = types.EventTypeMessageDone
