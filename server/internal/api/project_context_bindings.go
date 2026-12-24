package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mindfs/server/internal/kanban"
)

// 恢复时可复用业务 turn ID 和授权版本。每次绑定独享一个对象，
// 迟到的直接回调与清理函数都只认自己的绑定。授权版本由本轮校验器核对。
type projectToolTurn struct {
	id       string
	validate func(context.Context, string) error
}

func (b *routerToolBindings) BeginTurn(turnID string, specs []kanban.RouterToolSpec,
	validate func(context.Context, string) error) ([]kanban.RouterToolSpec, func()) {
	if b == nil {
		return nil, func() {}
	}
	turn := &projectToolTurn{id: strings.TrimSpace(turnID), validate: validate}
	handlers := make(map[string]func(ctx context.Context, args json.RawMessage) (string, error), len(specs))
	wrapped := make([]kanban.RouterToolSpec, 0, len(specs))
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
