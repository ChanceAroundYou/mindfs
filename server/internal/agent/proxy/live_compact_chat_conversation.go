package proxy

import (
	"log"
	"strings"

	"mindfs/server/internal/agent/fold"
)

// One `agy acp` process serves every conversation of an agent (the CLI reads
// its gateway URL once, at start), so the process token alone cannot identify
// whose request this is. Each main conversation request carries its session id
// in the system prompt as "Conversation ID: <uuid>", and that id is exactly the
// ACP `session/new` id the pool knows when it opens a session. Routing the fold
// on it keeps concurrent conversations on one token from sharing commits,
// calibration and ledger lines.
const antigravityConversationMarker = "Conversation ID: "

// antigravityConversationStateKey scopes a conversation to the shared process
// token that carried it. Scoping by token means two processes can never collide
// even if `agy` reused a conversation id.
func antigravityConversationStateKey(token, conversationID string) string {
	return token + "\x00" + conversationID
}

func validConversationID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, b := range []byte(id) {
		switch i {
		case 8, 13, 18, 23:
			if b != '-' {
				return false
			}
		default:
			if !isHexByte(b) {
				return false
			}
		}
	}
	return true
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// RegisterConversation registers one conversation inside a shared Antigravity
// process token. The token's state carries the transport (upstream URL and
// harness); this state carries fold ownership, so the fold kernel, commit log,
// calibration and ledger all stay per conversation.
//
// It returns false when the token is not registered, which means the pool did
// not bind this process and the request must be forwarded unfolded.
func (s *Server) RegisterConversation(token, conversationID, sessionKey string, foldAllowed bool) bool {
	token = strings.TrimSpace(token)
	conversationID = strings.TrimSpace(conversationID)
	if token == "" || conversationID == "" {
		return false
	}
	s.mu.Lock()
	owner, ok := s.sessions[token]
	key := antigravityConversationStateKey(token, conversationID)
	var old *sessionState
	if ok {
		old = s.sessions[key]
	}
	s.mu.Unlock()
	if !ok || owner.harness != harnessAntigravity {
		return false
	}
	if old != nil {
		old.foldMu.Lock()
		defer old.foldMu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The token may have been unregistered while we waited for the old record.
	if s.sessions[token] != owner || s.sessions[key] != old {
		return false
	}
	next := newSessionState(owner.harness, owner.realBaseURL, sessionKey, foldAllowed)
	next.transport = owner
	if old != nil {
		next.window.Generation = max(old.window.Generation, fold.CurrentWindowGeneration())
	}
	s.sessions[key] = next
	if owner.agyNative {
		owner.agyConversationRevision++
	}
	delete(s.unknownConversations, key)
	return true
}

// UnregisterConversation drops one conversation's fold state. The transport
// token outlives it because the shared process keeps sending through the URL it
// read at start.
func (s *Server) UnregisterConversation(token, conversationID string) {
	token = strings.TrimSpace(token)
	conversationID = strings.TrimSpace(conversationID)
	if token == "" || conversationID == "" {
		return
	}
	key := antigravityConversationStateKey(token, conversationID)
	s.mu.Lock()
	st := s.sessions[key]
	s.mu.Unlock()
	if st != nil {
		st.foldMu.Lock()
		defer st.foldMu.Unlock()
	}
	s.mu.Lock()
	if s.sessions[key] == st {
		if st != nil && st.transport != nil && st.transport.agyNative {
			st.transport.agyConversationRevision++
		}
		delete(s.sessions, key)
	}
	delete(s.unknownConversations, key)
	s.mu.Unlock()
}

// registeredConversationState returns the fold state key for this request when
// body names a conversation the pool registered. An empty return means forward
// unfolded: an unregistered conversation has no owner to attribute commits or
// usage to, and guessing the token's owner would mix two conversations.
func (s *Server) registeredConversationState(token string, body []byte, process *sessionState) (string, string, *sessionState) {
	id := antigravityConversationID(body)
	if id == "" {
		return "", "", nil
	}
	key := antigravityConversationStateKey(token, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[key]
	if st == nil || st.transport != process || s.sessions[token] != process {
		return "", id, nil
	}
	return key, id, st
}

// noteUnknownConversation logs the fail-closed path once per conversation, the
// same treatment Codex gives unknown threads. A title-generation request has no
// conversation id and is expected here; a main request with an id means the
// pool's registration lost a race, and folding resumes on the next turn.
func (s *Server) noteUnknownConversation(token, conversationID string) {
	key := antigravityConversationStateKey(token, conversationID)
	s.mu.Lock()
	if s.unknownConversations == nil {
		s.unknownConversations = make(map[string]struct{})
	}
	if _, seen := s.unknownConversations[key]; seen {
		s.mu.Unlock()
		return
	}
	s.unknownConversations[key] = struct{}{}
	s.mu.Unlock()
	log.Printf("[live-compact] antigravity conversation not registered token=%s conversation=%s; forwarding unfolded",
		ShortToken(token), shortConversationID(conversationID))
}

func shortConversationID(id string) string {
	const keep = 8
	if len(id) <= keep {
		return id
	}
	return id[:keep]
}

func (s *Server) ConversationBound(token, id, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[antigravityConversationStateKey(token, id)]
	return st != nil && st.sessionKey == key && st.transport != nil && st.transport == s.sessions[token]
}
