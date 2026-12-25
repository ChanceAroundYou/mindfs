package proxy

// noteRequestEstimate records this request's pre-fold size and returns how much
// it grew since the previous one. The first request of a session returns zero:
// its whole size would otherwise look like growth.
func (s *Server) noteRequestEstimate(token string, est int) int {
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	return s.noteRequestEstimateFor(token, st, est)
}

func (s *Server) noteRequestEstimateFor(token string, owner *sessionState, est int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return 0
	}
	growth := 0
	if owner.lastEstimate > 0 && est > owner.lastEstimate {
		growth = est - owner.lastEstimate
	}
	owner.lastEstimate = est
	return growth
}

// sessionCalibration returns the previous request's upstream/estimator pair.
// Missing values (first request, failed usage scan) leave the rail on its
// estimator-only fallback.
func (s *Server) sessionCalibration(token string) (actual, forwardEst int) {
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	return s.sessionCalibrationFor(token, st)
}

func (s *Server) sessionCalibrationFor(token string, owner *sessionState) (actual, forwardEst int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) || owner.calibrationReset {
		return 0, 0
	}
	return owner.lastActual, owner.lastForwardEst
}

// noteForwardEstimate records the estimator size of the body this request
// forwarded. It stays pending until this request's usage sample arrives: an
// estimate may only join the calibration pair together with the actual measured
// on the same request, or a small side request that never reports usage would
// pair its tiny body with the main conversation's actual.
func (s *Server) noteForwardEstimate(token string, est int) {
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	s.noteForwardEstimateFor(token, st, est)
}

func (s *Server) noteForwardEstimateFor(token string, owner *sessionState, est int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return
	}
	owner.pendingForwardEst = est
}

// auxiliarySample reports whether this sample belongs to a small side request
// (Claude Code's title/validation queries reuse the session key with a body a
// fraction of the conversation). Such a sample measures a different request
// than the pair describes, so accepting it makes the rail project the main
// conversation from a ratio that never held for it. calibrationReset marks the
// legitimate version of the same shape: the first sample after a compaction.
func (st *sessionState) auxiliarySample() bool {
	if st.calibrationReset || st.pendingForwardEst <= 0 || st.lastForwardEst <= 0 {
		return false
	}
	return st.pendingForwardEst*4 < st.lastForwardEst
}

// noteActualContext records the upstream-reported context size for the request
// that just finished, plus the two cache observations the cold-cache detector
// reads (design 2026-11-20 §5). Both an unseen usage block and a seen-but-zero
// count mean "no sample", and neither may overwrite a good size.
func (s *Server) noteActualContext(token string, totals usageTotals) {
	s.noteActualContextWithReason(token, totals, "")
}

func (s *Server) noteActualContextWithReason(token string, totals usageTotals, missingReason string) {
	// Compatibility wrapper for callers and older tests. Bind against the
	// current pending estimate, then use the same atomic, stale-safe path as
	// the live proxy handlers.
	totals.MissingReason = missingReason
	s.mu.Lock()
	st, ok := s.sessions[token]
	est := 0
	if ok {
		est = st.pendingForwardEst
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	// The legacy helper represents the response to the request that most
	// recently called noteForwardEstimate. It still has to reject a replacement
	// record or compaction between those two calls.
	req := s.bindCacheSampleRequestForOwner(token, st, est, false, "")
	if req != nil && req.auxiliary && totals.Seen {
		// Legacy direct callers historically updated the cache observation but
		// protected only the calibration pair. Bound proxy responses use the
		// stricter commitCacheSample path and never touch shared cache state.
		s.mu.Lock()
		if s.currentSessionLocked(token, st) {
			st.live.lastContext = totals.ContextTokens()
			st.live.lastCacheContext = totals.ContextTokens()
		}
		s.mu.Unlock()
	}
	_ = s.commitCacheSample(req, totals)
}

// noteFoldRewrite marks the next response as an expected cache rebuild after
// a verified new fold commit, preventing fold→miss→cold folding feedback.
func (s *Server) noteFoldRewrite(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.sessions[token]; ok {
		st.live.expectCacheRebuild = true
	}
}
