package agent

import (
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/fold"
)

// Only the winning session may report a window. Never route a late callback
// by session key alone: a reconnect may already own that key and thread.
type sessionWindowBridge struct {
	pool  *Pool
	entry *sessionEntry
}

// Attach to the exact retained entry after proxy registration. Do not hold
// p.mu: the adapter may immediately replay an observation through the bridge.
func (p *Pool) attachWindowObserver(entry *sessionEntry) {
	if p.compactProxy == nil || entry == nil {
		return
	}
	bridge := &sessionWindowBridge{pool: p, entry: entry}
	switch sess := entry.session.(type) {
	case interface {
		SetContextWindowObserver(claude.ContextWindowObserver)
	}:
		sess.SetContextWindowObserver(bridge)
	case interface {
		SetContextWindowObserver(codex.ContextWindowObserver)
	}:
		sess.SetContextWindowObserver(bridge)
	}
}

func (b *sessionWindowBridge) ObserveContextWindow(report fold.WindowObservation) {
	p, e := b.pool, b.entry
	p.mu.Lock()
	if e.closing || p.sessions[e.sessionKey] != e || (report.OwnerKey != "" && report.OwnerKey != e.sessionKey) {
		p.mu.Unlock()
		return
	}
	report.OwnerKey = e.sessionKey
	apply := p.compactProxy.BindWindowObservation(e.proxyToken, e.threadID, report)
	p.mu.Unlock()
	if apply != nil {
		apply()
	}
}
