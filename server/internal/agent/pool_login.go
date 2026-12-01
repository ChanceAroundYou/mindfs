package agent

import (
	"errors"
	"strings"

	"mindfs/server/internal/agent/acp"
	agenttypes "mindfs/server/internal/agent/types"
)

// NewLoginSession creates an ACP terminal-auth session without opening session/new.
// Antigravity rejects session/new before login, so the login button cannot reuse
// the normal agent pool session path (CUSTOM G-TY).
func (p *Pool) NewLoginSession(agentName, sessionKey, rootPath string) (agenttypes.Session, error) {
	agentName = strings.TrimSpace(agentName)
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return nil, errors.New("agent not found: " + agentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	if protocol != ProtocolACP {
		return nil, errors.New("terminal login is only supported by ACP agents")
	}
	if p.acp == nil {
		return nil, errors.New("agent runtime not configured")
	}
	return p.acp.NewLoginSession(acp.LoginOptions{
		AgentName:  agentName,
		SessionKey: sessionKey,
		Command:    def.Command,
		Args:       def.BuildArgs(rootPath),
		Env:        cloneEnv(def.Env),
		Cwd:        def.ResolveCwd(rootPath),
	})
}

// SubmitLoginInput forwards a pasted authorization code to the terminal login
// process identified by loginID. The value is never logged or persisted.
func (p *Pool) SubmitLoginInput(loginID, input string) error {
	return acp.SubmitTerminalLoginInput(loginID, input)
}
