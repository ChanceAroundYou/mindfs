package acp

import (
	"context"
	"errors"

	types "mindfs/server/internal/agent/types"
)

func (s *session) emitEvent(ev types.Event) {
	if s == nil {
		return
	}
	s.eventMu.RLock()
	onEvent := s.onEvent
	s.eventMu.RUnlock()
	if onEvent != nil {
		onEvent(ev)
	}
}

// LoginDeviceCode implements the UI device-code login path for Antigravity.
// Unlike Codex, agy does not expose URL/code over JSON-RPC; this runs the
// official terminal auth process and relays its output as login notices.
func (s *session) LoginDeviceCode(ctx context.Context) error {
	if s == nil || s.loginCommand == "" {
		return errors.New("terminal login is not supported by this runtime")
	}
	err := loginWithTerminal(ctx, terminalLoginOptions{
		AgentName:  s.agentName,
		SessionKey: s.sessionKey,
		Command:    s.loginCommand,
		Args:       s.loginArgs,
		Env:        s.loginEnv,
		Cwd:        s.loginCwd,
	}, func(notice types.LoginNotice) {
		s.emitEvent(types.Event{
			Type:      types.EventTypeLogin,
			SessionID: s.SessionID(),
			Data:      notice,
		})
	})
	if err != nil {
		return err
	}
	// 旧进程仍持有登录前的凭证视图；移除后下一次会话会重新 initialize。
	if s.onLoginSuccess != nil {
		return s.onLoginSuccess(s.agentName)
	}
	return nil
}
