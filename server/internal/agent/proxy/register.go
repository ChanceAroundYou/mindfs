package proxy

import (
	"strings"

	"mindfs/server/internal/agent/fold"
)

// Session registration. A session's harness decides which wire adapter parses
// and folds its requests; the adapter is chosen once, at registration.

// RegisterSession registers a new session token with its real upstream base URL.
// Called by the Pool when opening a Claude session.
func (s *Server) RegisterSession(token, realBaseURL string) {
	s.RegisterSessionWithKey(token, realBaseURL, "")
}

// RegisterSessionWithKey also records the MindFS session key so live-compact
// observations can be attributed without exposing the key in logs.
func (s *Server) RegisterSessionWithKey(token, realBaseURL, sessionKey string) {
	s.RegisterSessionWithHarness(token, realBaseURL, sessionKey, harnessClaude, true)
}

// RegisterSessionWithHarness registers a session that speaks one harness's wire
// format. Antigravity reaches the proxy through its gateway mode and needs the
// Chat Completions adapter instead of the default Messages one.
func (s *Server) RegisterSessionWithHarness(token, realBaseURL, sessionKey, harness string, foldAllowed bool) {
	s.registerSession(token, realBaseURL, sessionKey, harness, foldAllowed, nil, false)
}

func (s *Server) registerSession(token, realBaseURL, sessionKey, harness string, foldAllowed bool, archive *fold.TurnArchive, native bool) {
	// Concurrent openers must serialize against the actual displaced
	// record, including a winner that arrived while we waited.
	var old *sessionState
	for {
		old = s.lockFoldSession(token)
		s.mu.Lock()
		if s.sessions[token] == old {
			break
		}
		s.mu.Unlock()
		if old != nil {
			old.foldMu.Unlock()
		}
	}
	if old != nil {
		defer old.foldMu.Unlock()
	}
	harness = strings.ToLower(strings.TrimSpace(harness))
	if profile, ok := registeredHosts[harness]; !ok || !profile.actions.rewrite() {
		foldAllowed = false
		if !ok {
			harness = "unknown"
		}
	}
	next := newSessionState(harness, realBaseURL, sessionKey, foldAllowed)
	next.agyNative = native
	if archive != nil {
		next.turnArchive = archive
		next.commits = fold.NewCommits()
		next.firstForward = fold.NewFirstForwardState(nil)
	}
	if old != nil {
		next.window.Generation = max(old.window.Generation, fold.CurrentWindowGeneration())
	}
	s.sessions[token] = next
	s.mu.Unlock()
}

// RegisterSessionObserveOnly registers a session that may be measured but must
// never be folded. Isolated-ConfigDir sessions (Router, workflow recommenders,
// result transformers) inherit none of the user's tool permissions, so a
// pointer to an archive file could be unreadable for them; folding there would
// silently become lossy.
func (s *Server) RegisterSessionObserveOnly(token, realBaseURL, sessionKey string) {
	s.RegisterSessionWithHarness(token, realBaseURL, sessionKey, harnessClaude, false)
}

// UnregisterSession removes a session from the proxy state.
// Called by the Pool when a Claude session is closed.
func (s *Server) UnregisterSession(token string) {
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	if st != nil {
		st.foldMu.Lock()
		defer st.foldMu.Unlock()
	}
	s.mu.Lock()
	if s.sessions[token] == st {
		delete(s.sessions, token)
	}
	s.mu.Unlock()
}

// SessionFoldAllowed reports whether the given token may be folded. Unknown
// tokens return false. Used by diagnostics and tests; folding decisions inside
// the proxy use the same session state.
func (s *Server) SessionFoldAllowed(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	return ok && st.foldAllowed
}

// AGYNativeEnabled reports whether native tool-result compaction is configured.
func (s *Server) AGYNativeEnabled() bool {
	rt := s.harnessRuntimeFor(harnessAntigravity)
	return rt.cfg.Mode == LiveCompactOn && rt.cfg.FirstForwardOn() && rt.archive != nil && !s.liveCompactDisabled()
}

// RegisterAGYNative binds a shared process token without an upstream route.
func (s *Server) RegisterAGYNative(token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	s.registerSession(token, "", "", harnessAntigravity, false, nil, true)
}

// IsAGYNative identifies a currently registered native process token.
func (s *Server) IsAGYNative(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[token]
	return st != nil && st.agyNative
}

// AGYNativeTokenStatus distinguishes a missing transport from a gateway transport.
func (s *Server) AGYNativeTokenStatus(token string) (native, exists bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[token]
	return st != nil && st.agyNative, st != nil
}
