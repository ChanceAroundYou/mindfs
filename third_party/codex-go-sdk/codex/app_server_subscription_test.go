package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/fanwenlin/codex-go-sdk/types"
	"time"
)

func TestSubscriberPreservesSlowConsumerOrder(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	sub := a.subscribe()
	defer a.unsubscribe(sub)
	for i := 0; i < 1000; i++ {
		a.dispatchEvent(appEvent{Method: fmt.Sprint(i)})
	}
	for i := 0; i < 1000; i++ {
		select {
		case event := <-sub.events:
			if err := sub.consumed(event); err != nil || event.Method != fmt.Sprint(i) {
				t.Fatalf("event %d=%q err=%v", i, event.Method, err)
			}
		case <-time.After(time.Second):
			t.Fatal("missing event")
		}
	}
}
func TestSubscriberOverflowExplicit(t *testing.T) {
	for _, bytes := range []bool{false, true} {
		t.Run(fmt.Sprint(bytes), func(t *testing.T) {
			a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
			sub := a.subscribe()
			defer a.unsubscribe(sub)
			if bytes {
				a.dispatchEvent(appEvent{Method: strings.Repeat("x", appServerSubscriberBytes)})
			} else {
				for i := 0; i <= appServerSubscriberBuffer; i++ {
					a.dispatchEvent(appEvent{Method: "delta"})
				}
			}
			select {
			case <-sub.failed:
				if !errors.Is(sub.failure(), errSubscriberOverflow) {
					t.Fatalf("failure=%v", sub.failure())
				}
			default:
				t.Fatal("missing overflow")
			}
		})
	}
}
func TestSubscriptionConcurrentClose(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	sub := a.subscribe()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				a.dispatchEvent(appEvent{Method: "delta"})
			}
		}()
	}
	wg.Add(2)
	go func() { defer wg.Done(); a.unsubscribe(sub) }()
	go func() { defer wg.Done(); a.closeSubscribers() }()
	wg.Wait()
}
func TestSubscriberCancellationWhenOutputBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sub := newAppSubscription()
	out := make(chan ExecResult)
	result := make(chan error, 1)
	go func() { result <- sendSubscriptionResult(ctx, sub, out, ExecResult{Line: "x"}) }()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked sender")
	}
}

func TestStreamGoalReportsSubscriberOverflow(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	sub := a.subscribe()
	defer a.unsubscribe(sub)
	for i := 0; i <= appServerSubscriberBuffer; i++ {
		a.dispatchEvent(appEvent{Method: "delta"})
	}
	err := a.streamGoalContinuation(context.Background(), "thread", CodexExecArgs{}, nil, sub, make(chan ExecResult, 1))
	if !errors.Is(err, errSubscriberOverflow) || err.Error() != "app server event subscription overflow" {
		t.Fatalf("overflow error=%v", err)
	}
}
func TestCloseSubscribersDrainsQueuedTerminal(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	sub := a.subscribe()
	a.dispatchEvent(appEvent{Method: "turn/completed"})
	a.closeSubscribers()
	event, ok := <-sub.events
	if !ok || event.Method != "turn/completed" {
		t.Fatalf("event=%+v ok=%v", event, ok)
	}
	if err := sub.consumed(event); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-sub.events; ok {
		t.Fatal("expected closed subscription")
	}
}

type callbackWriteCloser struct{ write func([]byte) }

func (w callbackWriteCloser) Write(p []byte) (int, error) { w.write(p); return len(p), nil }
func (w callbackWriteCloser) Close() error                { return nil }

func TestRunTurnSubscribesBeforeStartResponse(t *testing.T) {
	for _, review := range []bool{false, true} {
		t.Run(fmt.Sprint(review), func(t *testing.T) {
			a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
			a.startOnce.Do(func() {})
			a.knownThreads["thread"] = struct{}{}
			a.stdin = callbackWriteCloser{write: func(raw []byte) {
				var req struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if err := json.Unmarshal(raw, &req); err != nil {
					panic(err)
				}
				if req.Method != "turn/start" && req.Method != "review/start" {
					panic(req.Method)
				}
				a.dispatchEvent(appEvent{Method: "item/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"id":"one","type":"agentMessage","text":"early"}}`)})
				a.dispatchEvent(appEvent{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"turn"}`)})
				a.pendingMu.Lock()
				ch := a.pending[req.ID]
				a.pendingMu.Unlock()
				ch <- rpcEnvelope{Result: json.RawMessage(`{"turn":{"id":"turn"}}`)}
			}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			id := "thread"
			hookCalls := 0
			ctx = WithTurnStartedHook(ctx, func(threadID, turnID string, rpc func(context.Context, string, interface{}) (json.RawMessage, error)) {
				hookCalls++
				if threadID != "thread" || turnID != "turn" || rpc == nil {
					t.Errorf("bad hook: %s %s", threadID, turnID)
				}
			})
			args := CodexExecArgs{Context: ctx, ThreadId: &id}
			output := make(chan ExecResult, 4)
			var err error
			if review {
				err = a.runReview(args, types.ReviewStartParams{}, output)
			} else {
				err = a.runTurn(args, output)
			}
			if err != nil {
				t.Fatal(err)
			}
			if (!review && hookCalls != 1) || (review && hookCalls != 0) {
				t.Fatalf("review=%v hookCalls=%d", review, hookCalls)
			}
			close(output)
			var got string
			for result := range output {
				got += result.Line
			}
			if !strings.Contains(got, "early") {
				t.Fatalf("missing early event: %q", got)
			}
		})
	}
}
