package proxy

import "mindfs/server/internal/agent/fold"

// BindWindowObservation captures the registered owner under the pool lock.
// Apply after releasing that lock, since another request may be folding.
func (s *Server) BindWindowObservation(token, thread string, report fold.WindowObservation) func() bool {
	if thread != "" {
		if report.ThreadID != "" && report.ThreadID != thread {
			return nil
		}
		token = threadStateKey(thread)
	}
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	if st == nil || report.OwnerKey == "" {
		return nil
	}
	return func() bool {
		st.foldMu.Lock()
		defer st.foldMu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.currentSessionLocked(token, st) || st.sessionKey != report.OwnerKey {
			return false
		}
		next, ok := fold.MergeWindowObservation(st.window, report, st.sessionKey)
		if ok {
			if report.Reset || st.window.Tokens != next.Tokens || st.window.ContextEpoch != next.ContextEpoch {
				st.windowRevision++
			}
			if report.Reset {
				st.calibrationReset = true
				st.lastActual, st.lastForwardEst, st.pendingForwardEst, st.lastEstimate = 0, 0, 0, 0
				st.live.lastContext = 0
				st.live.lastCacheContext, st.live.lastCacheRead, st.live.lastCacheCreation = 0, 0, 0
				st.live.expectCacheRebuild = false
				st.live.cacheSampleAppliedSeq = st.live.lastCacheSampleSeq
				s.markCacheUnobservedLocked(st, "window_reset")
			}
			st.window = next
		}
		return ok
	}
}

// ObserveSessionWindow records a harness-reported context window against the
// registered session. The observation is bound to one session key and to the
// record currently registered for the token; stale events and re-registration
// cannot write through to a replacement record.
func (s *Server) ObserveSessionWindow(token, sessionKey string, generation uint64, epoch int, tokens int, source string) bool {
	return s.ObserveSessionWindowEvent(token, fold.WindowObservation{WindowTokens: tokens, Source: source, Generation: generation, ContextEpoch: uint64(max(epoch, 0)), OwnerKey: sessionKey})
}

func (s *Server) ObserveSessionWindowEvent(token string, report fold.WindowObservation) bool {
	apply := s.BindWindowObservation(token, "", report)
	return apply != nil && apply()
}

// ResolveRequestWindow selects the window for one request using the required
// precedence: a fresh measured value, the session's still-valid measured
// value, explicit configuration, then the harness fallback. The returned
// source travels into fold.Request for diagnostics and must never be inferred
// from an adapter default.
func (s *Server) ResolveRequestWindow(token, harness string, observed, configured int) (int, string) {
	state, _ := s.SessionWindow(token)
	resolved := fold.ResolveRequestWindow(observed, state.Tokens, configured, fold.FallbackWindowForHarness(harness))
	return resolved.Tokens, resolved.Source
}

// ResetSessionWindow clears a session's retained window when its harness
// announces a native compaction or runtime model switch. Usage counters are
// deliberately outside fold.WindowState and remain untouched.
func (s *Server) ResetSessionWindow(token, sessionKey string, epoch int) bool {
	st := s.lockFoldSession(token)
	if st == nil {
		return false
	}
	defer st.foldMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, st) || st.sessionKey != sessionKey {
		return false
	}
	if uint64(max(epoch, 0)) < st.window.ContextEpoch {
		return false
	}
	st.windowRevision++
	st.window.ContextEpoch = uint64(epoch)
	st.window.Tokens = 0
	st.window.Source = fold.WindowSourceUnknown
	st.window.Generation = fold.NextWindowGeneration()
	return true
}

// SessionWindow returns the retained, same-generation window for a trace.
func (s *Server) SessionWindow(token string) (fold.WindowState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	if !ok || st == nil || !fold.ValidWindowTokens(st.window.Tokens) {
		return fold.WindowState{}, false
	}
	return st.window, true
}

// sessionWindowFor returns the already-owned window under the request's fold
// lock. The harness fallback and configured value are resolved by the policy
// layer only after this measured value has had priority.
func (s *Server) sessionWindowFor(token string, owner *sessionState) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) || !fold.ValidWindowTokens(owner.window.Tokens) {
		return 0, fold.WindowSourceUnknown
	}
	source := owner.window.Source
	if source == "" {
		source = fold.WindowSourceSession
	}
	return owner.window.Tokens, source
}
