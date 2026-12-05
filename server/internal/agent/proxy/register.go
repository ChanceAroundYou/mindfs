package proxy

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
	s.mu.Lock()
	s.sessions[token] = &sessionState{harness: harness, realBaseURL: realBaseURL, sessionKey: sessionKey, foldAllowed: foldAllowed}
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

// SetSessionFoldAllowed pauses or resumes folding for an existing token and
// reports whether the token was known. Antigravity needs this: one `agy acp`
// process is shared by every session of that agent, so its gateway URL (and
// therefore the proxy token) is fixed at process start. When a second session
// joins the shared process the two conversations would otherwise share one
// fold state and one ledger; pausing folding leaves both on the transparent
// path until the process is gone.
func (s *Server) SetSessionFoldAllowed(token string, allowed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	if ok {
		st.foldAllowed = allowed
	}
	return ok
}
