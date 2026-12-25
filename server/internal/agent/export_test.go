package agent

import (
	"context"

	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/types"
)

// NewTerminalTestPool uses the normal lease path without starting a CLI.
func NewTerminalTestPool(open func(context.Context, claude.OpenOptions) (types.Session, error)) *Pool {
	p := NewPool(Config{Agents: []Definition{{Name: "claude", Protocol: ProtocolClaudeSDK}}})
	p.openClaudeSession = open
	return p
}
