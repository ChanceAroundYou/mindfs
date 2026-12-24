package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mindfs/server/internal/kanban"
)

// Project Router 2a 工具绑定的 turn/授权守卫（G-WTQ）。
//
// routerToolBindings 仍保持「注册句柄按名字解析当前轮」的既有语义；项目上下文
// 回合用 BeginTurn/EndTurn 额外约束：本轮 handler 只在本 turn 仍是活动 turn 且
// turn 授权版本仍有效时执行，旧 turn 的直接回调与旧版本调用都被拒绝。

func (b *routerToolBindings) BeginTurn(turnID string, authVersion int64, specs []kanban.RouterToolSpec,
	validate func(ctx context.Context, toolName string) error) []kanban.RouterToolSpec {
	if b == nil {
		return nil
	}
	turnID = strings.TrimSpace(turnID)
	handlers := make(map[string]func(ctx context.Context, args json.RawMessage) (string, error), len(specs))
	wrapped := make([]kanban.RouterToolSpec, 0, len(specs))
	for _, spec := range specs {
		if spec.Handler == nil {
			continue
		}
		toolName := spec.Name
		actual := spec.Handler
		guarded := func(callCtx context.Context, args json.RawMessage) (string, error) {
			if err := b.validateTurnCall(callCtx, turnID, toolName, validate); err != nil {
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
	b.activeTurnID = turnID
	b.activeAuthVersion = authVersion
	b.turnValidate = validate
	b.mu.Unlock()
	return wrapped
}

func (b *routerToolBindings) validateTurnCall(ctx context.Context, turnID, toolName string,
	validate func(ctx context.Context, toolName string) error) error {
	if b == nil {
		return fmt.Errorf("router tool call %q rejected: bindings not configured", toolName)
	}
	b.mu.RLock()
	activeTurnID := b.activeTurnID
	activeValidate := b.turnValidate
	b.mu.RUnlock()
	if activeTurnID == "" || activeTurnID != turnID || activeValidate == nil {
		return fmt.Errorf("router tool call %q rejected: turn %s is no longer active", toolName, turnID)
	}
	// 用当前活动 turn 的校验器，而不是回调闭包里捕获的旧校验器：即使 turnID
	// 被复用，当前活动记录也已换代。
	if err := activeValidate(ctx, toolName); err != nil {
		return err
	}
	return nil
}

// EndTurn 只结束仍匹配的活动 turn；旧 turn 迟到的结束不会清掉新 turn 的绑定。
func (b *routerToolBindings) EndTurn(turnID string) {
	if b == nil {
		return
	}
	turnID = strings.TrimSpace(turnID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeTurnID == "" || b.activeTurnID != turnID {
		return
	}
	b.handlers = make(map[string]func(ctx context.Context, args json.RawMessage) (string, error))
	b.specs = nil
	b.activeTurnID = ""
	b.activeAuthVersion = 0
	b.turnValidate = nil
}
