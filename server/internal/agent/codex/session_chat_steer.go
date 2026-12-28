package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

type codexRPC = func(context.Context, string, interface{}) (json.RawMessage, error)
type chatSteerTurnKey struct{}

type chatSteerTurn struct {
	mindfsID, threadID, nativeID string
	ctx                          context.Context
	rpc                          codexRPC
	ended                        bool
	generation                   uint64
}

const chatSteerTimeout = 10 * time.Second

func (s *session) ChatSteerTarget() (string, func(context.Context, string) (types.SteerReceipt, error)) {
	s.steerMu.Lock()
	target := s.chatTurn
	if target == nil || target.ended || target.rpc == nil || target.ctx.Err() != nil || s.HasPendingQuestion() {
		s.steerMu.Unlock()
		return "", nil
	}
	id, threadID, nativeID, rpc, generation := target.mindfsID, target.threadID, target.nativeID, target.rpc, target.generation
	s.steerMu.Unlock()
	return id, func(ctx context.Context, text string) (types.SteerReceipt, error) {
		if strings.TrimSpace(text) == "" || strings.HasPrefix(strings.TrimSpace(text), "/") {
			return types.SteerReceiptRejected, errors.New("steer requires ordinary text")
		}
		s.steerMu.Lock()
		valid := s.chatTurn == target && !target.ended && target.generation == generation && target.ctx.Err() == nil && target.threadID == threadID && target.nativeID == nativeID && !s.HasPendingQuestion()
		s.steerMu.Unlock()
		if !valid {
			return types.SteerReceiptRejected, errors.New("chat turn is no longer eligible")
		}
		if err := ctx.Err(); err != nil {
			return types.SteerReceiptRejected, err
		}
		rpcCtx, cancel := context.WithTimeout(ctx, chatSteerTimeout)
		defer cancel()
		stop := context.AfterFunc(target.ctx, cancel)
		defer stop()
		type result struct {
			raw json.RawMessage
			err error
		}
		done := make(chan result, 1)
		go func() {
			defer func() {
				if v := recover(); v != nil {
					done <- result{err: fmt.Errorf("steer RPC panic: %v", v)}
				}
			}()
			raw, err := rpc(rpcCtx, "turn/steer", map[string]any{"threadId": threadID, "expectedTurnId": nativeID, "input": []map[string]string{{"type": "text", "text": text}}})
			done <- result{raw, err}
		}()
		select {
		case <-rpcCtx.Done():
			return types.SteerReceiptUnknown, rpcCtx.Err()
		case res := <-done:
			if res.err != nil {
				var rpcErr *codexsdk.RPCError
				if errors.As(res.err, &rpcErr) && (rpcErr.Code == -32600 || rpcErr.Code == -32602) {
					return types.SteerReceiptRejected, res.err
				}
				return types.SteerReceiptUnknown, res.err
			}
			var response struct {
				TurnID string `json:"turnId"`
			}
			if err := json.Unmarshal(res.raw, &response); err != nil || response.TurnID != nativeID {
				return types.SteerReceiptUnknown, errors.New("invalid or mismatched steer acknowledgement")
			}
			return types.SteerReceiptConfirmed, nil
		}
	}
}

func (s *session) endChatSteer(ctx context.Context) {
	target, _ := ctx.Value(chatSteerTurnKey{}).(*chatSteerTurn)
	if target == nil {
		return
	}
	s.steerMu.Lock()
	target.ended = true
	s.steerMu.Unlock()
}
