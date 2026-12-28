package codex

import (
	"context"
	"encoding/json"
)

// TurnStartedHook is invoked only after a normal turn/start returns its ID.
// The RPC function is bound to the app-server that started that turn.
type TurnStartedHook func(threadID, turnID string, rpc func(context.Context, string, interface{}) (json.RawMessage, error))
type turnStartedHookKey struct{}

func WithTurnStartedHook(ctx context.Context, hook TurnStartedHook) context.Context {
	return context.WithValue(ctx, turnStartedHookKey{}, hook)
}
