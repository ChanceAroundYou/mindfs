package types

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
)

type TurnCanceler struct {
	mu     sync.RWMutex
	cancel context.CancelFunc
	turnID uint64
}

func (t *TurnCanceler) Begin(parent context.Context) (context.Context, uint64) {
	turnCtx, cancel := context.WithCancel(parent)
	turnID := atomic.AddUint64(&t.turnID, 1)

	t.mu.Lock()
	t.cancel = cancel
	t.turnID = turnID
	t.mu.Unlock()

	return turnCtx, turnID
}

func (t *TurnCanceler) Cancel() {
	t.mu.RLock()
	cancel := t.cancel
	t.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
}

func (t *TurnCanceler) End(turnID uint64) {
	t.mu.Lock()
	if t.turnID == turnID {
		t.cancel = nil
	}
	t.mu.Unlock()
}

// promptTurnIDContextKey 是「本轮要递给 ACP 的 prompt messageId」的 context 键。
// 用私有类型，避免与别的 context 值撞键。
type promptTurnIDContextKey struct{}

// WithPromptTurnID 把本轮的 MindFS mindfs_id 放进 context，供 ACP 适配器当作
// `PromptRequest.MessageId` 递出去（D3：一个逻辑 id 一种表示）。
//
// 为什么走 context 而不是给 `Session.SendMessage` 加参数：`SendMessage` 是三个
// agent 共用的接口，加参数要动三处实现 + 所有调用方；而 mindfs_id 本来就是
// 「这一轮」的上下文，与 `WithExchangeSource` / `WithExchangeIdentity` 同一层。
func WithPromptTurnID(ctx context.Context, turnID string) context.Context {
	return context.WithValue(ctx, promptTurnIDContextKey{}, turnID)
}

// PromptTurnIDFromContext 取出 WithPromptTurnID 放的 mindfs_id；没有则空串。
func PromptTurnIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	turnID, _ := ctx.Value(promptTurnIDContextKey{}).(string)
	return strings.TrimSpace(turnID)
}

type routerOutputSchemaKey struct{}

// WithRouterOutputSchema scopes a structured final response to this Router
// turn. The schema is supplied by the caller, never inferred from prompt text.
func WithRouterOutputSchema(ctx context.Context, schema json.RawMessage) context.Context {
	return context.WithValue(ctx, routerOutputSchemaKey{}, schema)
}

func RouterOutputSchemaFromContext(ctx context.Context) json.RawMessage {
	schema, _ := ctx.Value(routerOutputSchemaKey{}).(json.RawMessage)
	return schema
}

// ErrJoinedTurnInterrupted prevents automatic replay after a transport failure
// in a conversation that may already have received additional user input.
var ErrJoinedTurnInterrupted = errors.New("AGY interrupted during prompt handoff")

type steerSubmittedKey struct{}

// WithSteerSubmitted lets a joined prompt free the FIFO head on transport
// handoff while the final receipt is still outstanding.
func WithSteerSubmitted(ctx context.Context, submitted func()) context.Context {
	return context.WithValue(ctx, steerSubmittedKey{}, submitted)
}

func NotifySteerSubmitted(ctx context.Context) {
	if submitted, ok := ctx.Value(steerSubmittedKey{}).(func()); ok {
		submitted()
	}
}

type steerSettledKey struct{}

// WithSteerSettled provides a short handoff for an explicit refusal. The
// receiver closes settled after applying the receipt to its queue and journal.
func WithSteerSettled(ctx context.Context, settled <-chan struct{}) context.Context {
	return context.WithValue(ctx, steerSettledKey{}, settled)
}

func SteerSettled(ctx context.Context) <-chan struct{} {
	settled, _ := ctx.Value(steerSettledKey{}).(<-chan struct{})
	return settled
}

// Notify only once a native turn can accept follow-ups, never on mere reservation.
type steerReadyKey struct{}

func WithSteerReady(ctx context.Context, ready func()) context.Context {
	return context.WithValue(ctx, steerReadyKey{}, ready)
}
func NotifySteerReady(ctx context.Context) {
	if ready, ok := ctx.Value(steerReadyKey{}).(func()); ok {
		ready()
	}
}
