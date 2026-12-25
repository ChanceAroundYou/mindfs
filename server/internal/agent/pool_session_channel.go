package agent

import (
	"mindfs/internal/sessionipc"
	agenttypes "mindfs/server/internal/agent/types"
)

// SessionChannelPID rechecks the actual retained pool entry on every call.
// A matching name, a cached process ID or an adapter with a shared runtime
// is insufficient. An entry disappears before the subprocess is closed.
func (p *Pool) SessionChannelPID(key string, runtime agenttypes.Session) int {
	p.mu.Lock()
	entry := p.sessions[key]
	if p.closed || entry == nil || entry.closing || entry.channel == "" || entry.session != runtime || entry.activeUses == 0 || entry.workerLease != nil {
		p.mu.Unlock()
		return 0
	}
	p.mu.Unlock()
	proc, ok := runtime.(processIDProvider)
	if !ok {
		return 0
	}
	return proc.ProcessID()
}

func channelEnv(env map[string]string, addr string) map[string]string {
	if addr != "" {
		if env == nil {
			env = make(map[string]string)
		}
		env[sessionipc.Env] = addr
		// Override a possible inherited legacy value from the daemon's environment.
		env["MINDFS_CALLER_TOKEN"] = ""
	}
	return env
}

// SessionChannelChanged lets the opener retire a cached SDK process before
// changing between a task execution and an ordinary conversation.
func (p *Pool) SessionChannelChanged(key, channel string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.sessions[key]
	return e != nil && e.channel != channel
}

// CloseFailedChannel closes only the affected runtime. A late failure must
// never tear down a replacement process or another chat on the same model.
func (p *Pool) CloseFailedChannel(failed agenttypes.Session) bool {
	if failed == nil {
		return false
	}
	legacy := false
	entries := p.takeSessions(func(e *sessionEntry) bool {
		if e.session != failed {
			return false
		}
		if e.channel == "" {
			legacy = true
			return false
		}
		return true
	})
	if len(entries) == 0 {
		// A late failure for an already evicted runtime must not recycle its replacement.
		return !legacy
	}
	p.closeSessions(entries)
	return true
}

// SupportsSessionChannel describes execution ownership independently of how
// a harness receives its instructions. ACP delivers instructions in a turn.
func (p *Pool) SupportsSessionChannel(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	def, ok := p.cfg.GetAgent(name)
	if !ok {
		return false
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(name)
	}
	return protocol == ProtocolClaudeSDK || protocol == ProtocolCodexSDK || protocol == ProtocolACP
}
