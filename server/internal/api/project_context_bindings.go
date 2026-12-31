package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mindfs/server/internal/mindfs"
)

// 恢复时可复用业务 turn ID 和授权版本。每次绑定独享一个对象，
// 迟到的直接回调与清理函数都只认自己的绑定。授权版本由本轮校验器核对。
type projectToolTurn struct {
	id       string
	validate func(context.Context, string) error
}

func (b *routerToolBindings) BeginTurn(turnID string, specs []mindfs.RouterToolSpec,
	validate func(context.Context, string) error) ([]mindfs.RouterToolSpec, func()) {
	if b == nil {
		return nil, func() {}
	}
	turn := &projectToolTurn{id: strings.TrimSpace(turnID), validate: validate}
	handlers := make(map[string]func(ctx context.Context, args json.RawMessage) (string, error), len(specs))
	wrapped := make([]mindfs.RouterToolSpec, 0, len(specs))
	for _, spec := range specs {
		if spec.Handler == nil {
			continue
		}
		toolName := spec.Name
		actual := spec.Handler
		guarded := func(callCtx context.Context, args json.RawMessage) (string, error) {
			if err := b.validateTurnCall(callCtx, turn, toolName); err != nil {
				return "", err
			}
			return actual(callCtx, args)
		}
		next := spec
		next.Handler = guarded
		wrapped = append(wrapped, next)
		handlers[spec.Name] = guarded
	}
	b.mu.Lock()
	b.handlers = handlers
	b.specs = wrapped
	b.activeTurn = turn
	b.mu.Unlock()
	return wrapped, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.activeTurn == turn {
			b.handlers = nil
			b.specs = nil
			b.activeTurn = nil
		}
	}
}

func (b *routerToolBindings) validateTurnCall(ctx context.Context, turn *projectToolTurn, toolName string) error {
	b.mu.RLock()
	active := b.activeTurn == turn
	b.mu.RUnlock()
	if !active || turn.id == "" || turn.validate == nil {
		return fmt.Errorf("router tool call %q rejected: turn %s is no longer active", toolName, turn.id)
	}
	return turn.validate(ctx, toolName)
}

// SDK callbacks can start a fresh context, notably in the Claude MCP bridge.
// The closure is private to one BeginTurn. Its guard runs before this wrapper,
// so a late callback cannot pick up a replacement turn with the same ID.
func projectTurnHandlers(turn *mindfs.ProjectContextTurn, specs []mindfs.RouterToolSpec) []mindfs.RouterToolSpec {
	out := append([]mindfs.RouterToolSpec(nil), specs...)
	for i, spec := range specs {
		if spec.Handler == nil {
			continue
		}
		out[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			if current, ok := mindfs.ProjectContextTurnFromContext(ctx); ok && current != turn {
				return "", mindfs.ErrProjectContextTurnInactive
			}
			return spec.Handler(mindfs.WithProjectContextTurn(ctx, turn), raw)
		}
	}
	return out
}
