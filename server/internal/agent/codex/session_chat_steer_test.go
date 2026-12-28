package codex

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

func TestChatSteerTargetBoundAndAcknowledged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := &chatSteerTurn{mindfsID: "mindfs-1", threadID: "thread-1", nativeID: "turn-1", ctx: ctx}
	var params map[string]any
	target.rpc = func(_ context.Context, method string, p interface{}) (json.RawMessage, error) {
		if method != "turn/steer" {
			t.Errorf("method %s", method)
		}
		params = p.(map[string]any)
		return json.RawMessage(`{"turnId":"turn-1"}`), nil
	}
	s := &session{chatTurn: target}
	id, steer := s.ChatSteerTarget()
	if id != "mindfs-1" || steer == nil {
		t.Fatalf("target %q %v", id, steer != nil)
	}
	receipt, err := steer(context.Background(), "continue")
	if err != nil || receipt != types.SteerReceiptConfirmed || params["threadId"] != "thread-1" || params["expectedTurnId"] != "turn-1" {
		t.Fatalf("receipt=%s err=%v params=%v", receipt, err, params)
	}
	s.endChatSteer(context.WithValue(ctx, chatSteerTurnKey{}, target))
	if _, steer := s.ChatSteerTarget(); steer != nil {
		t.Fatal("ended target exposed")
	}
	if receipt, _ = steer(context.Background(), "late"); receipt != types.SteerReceiptRejected {
		t.Fatalf("stale receipt %s", receipt)
	}
}

func TestChatSteerUnknownAndIneligible(t *testing.T) {
	ctx := context.Background()
	target := &chatSteerTurn{mindfsID: "id", threadID: "thread", nativeID: "turn", ctx: ctx}
	s := &session{chatTurn: target}
	for _, raw := range []string{`{}`, `{"turnId":"other"}`, `invalid`} {
		target.rpc = func(context.Context, string, interface{}) (json.RawMessage, error) { return json.RawMessage(raw), nil }
		_, steer := s.ChatSteerTarget()
		receipt, _ := steer(ctx, "message")
		if receipt != types.SteerReceiptUnknown {
			t.Fatalf("%s: %s", raw, receipt)
		}
	}
	target.rpc = func(context.Context, string, interface{}) (json.RawMessage, error) {
		return nil, errors.New("disconnected")
	}
	_, steer := s.ChatSteerTarget()
	receipt, _ := steer(ctx, "message")
	if receipt != types.SteerReceiptUnknown {
		t.Fatal(receipt)
	}
	s.questionWaits = map[string]chan codexAskUserAnswerResult{"question": make(chan codexAskUserAnswerResult)}
	if _, steer := s.ChatSteerTarget(); steer != nil {
		t.Fatal("pending question exposed")
	}
	if receipt, _ := steer(ctx, "message"); receipt != types.SteerReceiptRejected {
		t.Fatal(receipt)
	}
}

func TestChatSteerReturnsOnDeadlineWithBlockedRPC(t *testing.T) {
	release := make(chan struct{})
	target := &chatSteerTurn{mindfsID: "id", threadID: "thread", nativeID: "turn", ctx: context.Background(), rpc: func(context.Context, string, interface{}) (json.RawMessage, error) {
		<-release
		return json.RawMessage(`{"turnId":"turn"}`), nil
	}}
	s := &session{chatTurn: target}
	_, steer := s.ChatSteerTarget()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	receipt, err := steer(ctx, "message")
	close(release)
	if receipt != types.SteerReceiptUnknown || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%s %v", receipt, err)
	}
}

func TestChatSteerRPCErrorAndPanic(t *testing.T) {
	target := &chatSteerTurn{mindfsID: "id", threadID: "thread", nativeID: "turn", ctx: context.Background()}
	s := &session{chatTurn: target}
	for _, tc := range []struct {
		name string
		rpc  codexRPC
		want types.SteerReceipt
	}{
		{"explicit rejection", func(context.Context, string, interface{}) (json.RawMessage, error) {
			return nil, &codexsdk.RPCError{Code: -32602, Message: "turn mismatch"}
		}, types.SteerReceiptRejected},
		{"internal failure", func(context.Context, string, interface{}) (json.RawMessage, error) {
			return nil, &codexsdk.RPCError{Code: -32603, Message: "internal"}
		}, types.SteerReceiptUnknown},
		{"panic", func(context.Context, string, interface{}) (json.RawMessage, error) { panic("test") }, types.SteerReceiptUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target.rpc = tc.rpc
			_, steer := s.ChatSteerTarget()
			receipt, err := steer(context.Background(), "message")
			if receipt != tc.want || err == nil {
				t.Fatalf("%s %v", receipt, err)
			}
		})
	}
}
