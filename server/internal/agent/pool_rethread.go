package agent

import (
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
)

func compactMayRead(in agenttypes.OpenSessionInput) bool {
	return strings.TrimSpace(in.ConfigDir) == "" && in.ToolPolicy == nil && len(in.Tools) == 0
}

func (p *Pool) RegisterRethreadedThread(sessionKey, threadID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bindThreadLocked(p.sessions[strings.TrimSpace(sessionKey)], threadID, true)
}

// SDK callbacks capture the winning entry, never just its reusable key.
func (p *Pool) bindThread(e *sessionEntry, id string, switched bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bindThreadLocked(e, id, switched)
}

func (p *Pool) bindThreadLocked(e *sessionEntry, id string, switched bool) {
	id = strings.TrimSpace(id)
	if p.compactProxy == nil || id == "" || e == nil || e.closing || p.sessions[e.sessionKey] != e {
		return
	}
	if e.threadID == id && !switched {
		if key, ok := p.compactProxy.ThreadSessionKey(id); ok && key == e.sessionKey {
			return
		}
	}
	if e.threadID != "" && e.threadID != id {
		if !switched {
			return
		} // delayed thread/started after a rethread
		p.detachCompactLocked(e)
	}
	e.threadID = id
	if p.syncCompactLocked(e, nil) && switched {
		p.compactProxy.MarkProviderSwitch(id)
	}
}

func (p *Pool) compactThread(e *sessionEntry, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.closing || p.sessions[e.sessionKey] != e || e.threadID != id {
		return
	}
	if owner, ok := p.compactProxy.ThreadSessionKey(id); ok && owner == e.sessionKey {
		p.compactProxy.SignalCompact(id)
	}
}

func (p *Pool) detachCompact(e *sessionEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.detachCompactLocked(e)
}

// Session.Close may return after a replacement already opened. Never tear
// down the replacement's thread or shared-process conversation.
func (p *Pool) detachCompactLocked(e *sessionEntry) {
	p.syncCompactLocked(e, e)
}

// A thread or a conversation can temporarily have two live claimants.
// Drop its routing record during the conflict, then restore the survivor.
func (p *Pool) syncCompactLocked(e, exclude *sessionEntry) bool {
	if p.compactProxy == nil || e.threadID == "" && e.conversationID == "" {
		return false
	}
	var owner *sessionEntry
	for _, candidate := range p.sessions {
		if candidate == nil || candidate == exclude || candidate.closing {
			continue
		}
		if e.threadID != "" {
			if candidate.threadID != e.threadID {
				continue
			}
		} else if e.proxyToken != candidate.proxyToken || e.conversationID != candidate.conversationID {
			continue
		}
		if owner != nil {
			owner = nil
			break
		}
		owner = candidate
	}
	if owner == nil {
		if e.threadID != "" {
			p.compactProxy.UnregisterThread(e.threadID)
		} else {
			p.compactProxy.UnregisterConversation(e.proxyToken, e.conversationID)
		}
		return false
	}
	if e.threadID != "" {
		if exclude != nil {
			if id, ok := p.compactProxy.ThreadSessionKey(e.threadID); ok && id == owner.sessionKey {
				return true
			}
		}
		p.compactProxy.RegisterThreadWithAccess(e.threadID, owner.sessionKey, !owner.compactRestricted)
		return true
	}
	if exclude != nil && p.compactProxy.ConversationBound(e.proxyToken, e.conversationID, owner.sessionKey) {
		return true
	}
	return p.compactProxy.RegisterConversation(e.proxyToken, e.conversationID, owner.sessionKey, !owner.compactRestricted)
}
