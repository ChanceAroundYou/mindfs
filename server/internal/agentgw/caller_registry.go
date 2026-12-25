package agentgw

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
)

// callerTokenBytes is the entropy carried by each caller token (24 bytes →
// 32 base64url characters, no padding).
const callerTokenBytes = 24

// CallerRegistry maps opaque caller tokens to identities. Tokens live only in
// memory: a daemon restart intentionally invalidates every outstanding token so
// a resumed session must re-issue one (the gateway reports
// caller_token_expired).
//
// The registry is safe for concurrent use. Identity resolution is indexed by
// token, and RevokeSession is indexed by session key for O(1) cleanup when a
// session closes.
type CallerRegistry struct {
	Channels    *SessionChannels // assigned once before workspace startup
	mu          sync.RWMutex
	byToken     map[string]CallerIdentity
	bySession   map[string]map[string]struct{}
	inboundHop  map[string]int
	promptModel map[string]string // token → model of last successful ordinary turn
}

// NewCallerRegistry returns an empty registry. A fresh registry rejects every
// token issued by an earlier instance, which is how restart expiry works.
func NewCallerRegistry() *CallerRegistry {
	return &CallerRegistry{
		byToken:     make(map[string]CallerIdentity),
		bySession:   make(map[string]map[string]struct{}),
		inboundHop:  make(map[string]int),
		promptModel: make(map[string]string),
	}
}

// Issue mints a new token for id and indexes it. A non-empty SessionKey makes
// the token revocable via RevokeSession.
func (r *CallerRegistry) Issue(id CallerIdentity) string {
	token := newCallerToken(r)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byToken[token] = id
	if id.SessionKey != "" {
		tokens, ok := r.bySession[id.SessionKey]
		if !ok {
			tokens = make(map[string]struct{})
			r.bySession[id.SessionKey] = tokens
		}
		tokens[token] = struct{}{}
	}
	return token
}

// ReplaceSessionToken revokes any prior tokens bound to id.SessionKey (without
// clearing its active inboundHop) and mints a fresh token for id. Callers use
// it when a session changes scope (e.g. switches agent) so TokenForSession
// remains deterministic and stale identities cannot linger.
func (r *CallerRegistry) ReplaceSessionToken(id CallerIdentity) string {
	token := newCallerToken(r)
	r.mu.Lock()
	defer r.mu.Unlock()
	if id.SessionKey != "" {
		if prior, ok := r.bySession[id.SessionKey]; ok {
			for old := range prior {
				delete(r.byToken, old)
				delete(r.promptModel, old)
			}
			delete(r.bySession, id.SessionKey)
		}
		r.bySession[id.SessionKey] = map[string]struct{}{token: {}}
	}
	r.byToken[token] = id
	return token
}

// Resolve returns the identity for token. An unknown token (including one from
// a previous daemon lifetime) resolves false.
func (r *CallerRegistry) Resolve(token string) (CallerIdentity, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byToken[token]
	return id, ok
}

// TokenForSession returns a live token already issued for sessionKey. Callers
// use it to keep the same token across resume turns instead of minting a new
// one per prompt. The bool is false when none survives (new session or daemon
// restart).
func (r *CallerRegistry) TokenForSession(sessionKey string) (string, CallerIdentity, bool) {
	if sessionKey == "" {
		return "", CallerIdentity{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for token := range r.bySession[sessionKey] {
		if id, ok := r.byToken[token]; ok {
			return token, id, true
		}
	}
	return "", CallerIdentity{}, false
}

// RevokeSession drops every token issued for sessionKey.
func (r *CallerRegistry) RevokeSession(sessionKey string) {
	if sessionKey == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Channels.revoke(sessionKey)
	delete(r.inboundHop, sessionKey)
	r.dropTokensLocked(sessionKey)
}

// RetireTokens preserves inbound message hop accounting during migration.
func (r *CallerRegistry) RetireTokens(sessionKey string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropTokensLocked(sessionKey)
}

func (r *CallerRegistry) dropTokensLocked(sessionKey string) {
	tokens, ok := r.bySession[sessionKey]
	if !ok {
		return
	}
	for token := range tokens {
		delete(r.byToken, token)
		delete(r.promptModel, token)
	}
	delete(r.bySession, sessionKey)
}

// RuntimePromptSent tracks prompt delivery separately from credential issuance.
// Reopening a native thread may keep its old developer instructions.
func (r *CallerRegistry) RuntimePromptSent(token, model string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	sent, ok := r.promptModel[token]
	return ok && sent == model
}

// RecordRuntimePrompt cannot revive a token revoked during a turn.
func (r *CallerRegistry) RecordRuntimePrompt(token, model string, sent bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, live := r.byToken[token]; !live {
		return
	}
	if !sent {
		delete(r.promptModel, token)
		return
	}
	r.promptModel[token] = model
}

// SetSessionInboundHop records the hop depth of the message a session is
// currently handling, so its outbound agent messages can be stamped
// inboundHop+1. A depth <= 0 clears the entry.
func (r *CallerRegistry) SetSessionInboundHop(sessionKey string, hopDepth int) {
	if sessionKey == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if hopDepth <= 0 {
		delete(r.inboundHop, sessionKey)
		return
	}
	r.inboundHop[sessionKey] = hopDepth
}

// ClearSessionInboundHop forgets the inbound hop depth for sessionKey.
func (r *CallerRegistry) ClearSessionInboundHop(sessionKey string) {
	if sessionKey == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inboundHop, sessionKey)
}

// SessionInboundHop returns the recorded inbound hop depth, or 0 when absent.
func (r *CallerRegistry) SessionInboundHop(sessionKey string) int {
	if sessionKey == "" {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.inboundHop[sessionKey]
}

// DeriveRole decides the caller role from the work context: a direct task is a
// worker, an unattended run is scheduled, everything else is an interactive
// chat.
func (r *CallerRegistry) DeriveRole(taskID string, scheduled bool) CallerRole {
	if taskID != "" {
		return RoleWorker
	}
	if scheduled {
		return RoleSchedule
	}
	return RoleChat
}

func newCallerToken(r *CallerRegistry) string {
	for {
		var raw [callerTokenBytes]byte
		if _, err := rand.Read(raw[:]); err != nil {
			panic("agentgw: crypto/rand failed: " + err.Error())
		}
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		r.mu.RLock()
		_, taken := r.byToken[token]
		r.mu.RUnlock()
		if !taken {
			return token
		}
	}
}
