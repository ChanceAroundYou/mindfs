package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fanwenlin/codex-go-sdk/types"
)

func TestCanceledCallWaitingForWriterDoesNotWrite(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	var writes atomic.Int32
	a.stdin = callbackWriteCloser{write: func([]byte) { writes.Add(1) }}
	a.writeMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := a.call(ctx, "turn/steer", map[string]string{"expectedTurnId": "turn"}); done <- err }()
	deadline := time.After(time.Second)
	for {
		a.pendingMu.Lock()
		count := len(a.pending)
		a.pendingMu.Unlock()
		if count == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("call did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	a.writeMu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("call did not stop")
	}
	if writes.Load() != 0 {
		t.Fatalf("canceled call wrote %d requests", writes.Load())
	}
}

func TestHookRequiresRealStartID(t *testing.T) {
	a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	a.startOnce.Do(func() {})
	a.knownThreads["thread"] = struct{}{}
	a.stdin = callbackWriteCloser{write: func(raw []byte) {
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			panic(err)
		}
		a.pendingMu.Lock()
		ch := a.pending[req.ID]
		a.pendingMu.Unlock()
		ch <- rpcEnvelope{Result: json.RawMessage(`{}`)}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	ctx = WithTurnStartedHook(ctx, func(string, string, func(context.Context, string, interface{}) (json.RawMessage, error)) { calls++ })
	id := "thread"
	_ = a.runTurn(CodexExecArgs{Context: ctx, ThreadId: &id}, make(chan ExecResult, 4))
	if calls != 0 {
		t.Fatal("hook fired without turn id")
	}
}

func TestRPCErrorIsDistinctFromDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name       string
		disconnect bool
	}{{name: "rejection"}, {name: "disconnect", disconnect: true}} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
			a.stdin = callbackWriteCloser{write: func(raw []byte) {
				if tc.disconnect {
					a.failPendingCalls()
					return
				}
				var req struct {
					ID int64 `json:"id"`
				}
				if err := json.Unmarshal(raw, &req); err != nil {
					panic(err)
				}
				a.handleLine(fmt.Sprintf(`{"id":%d,"error":{"code":-32600,"message":"turn mismatch"}}`, req.ID))
			}}
			_, err := a.call(context.Background(), "turn/steer", nil)
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) == tc.disconnect {
				t.Fatalf("wrong error kind: %T %v", err, err)
			}
			if err == nil {
				t.Fatal("missing error")
			}
		})
	}
}
