package proxy

import (
	"time"

	"mindfs/server/internal/agent/fold"
)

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
	if !s.currentSessionLocked(token, owner) {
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
	if !totals.Seen {
		// Missing usage is unknown, not zero and not a preserved miss streak.
		// Mark the cache state unknown and clear the streak so the conservative
		// cold policy cannot mistake stale observations for this request.
		s.mu.Lock()
		defer s.mu.Unlock()
		st, ok := s.sessions[token]
		if !ok {
			return
		}
		st.live.cacheUnknown = true
		st.live.noReadStreak = 0
		// Keep expectCacheRebuild: a missing sample neither proves the cache
		// was warm nor consumes the one expected miss after our own rewrite.
		if missingReason == "" {
			missingReason = fold.UsageMissingNoUsageBlock
		}
		st.live.cacheMissingReason = missingReason
		st.live.lastCacheState = ""
		return
	}
	actual := totals.ContextTokens()
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	if !ok {
		return
	}
	st.live.lastUsageAt = time.Now()
	st.live.cacheUnknown = false
	st.live.cacheMissingReason = ""
	st.live.lastCacheContext = actual
	st.live.lastCacheCreation = totals.CacheCreationInputTokens
	st.live.lastCacheRead = totals.CacheReadInputTokens
	if actual > 0 {
		st.live.lastContext = actual
		if !st.auxiliarySample() {
			st.lastActual = actual
			// Commit the pair atomically: whenever the estimate is known, the
			// other half of the pair is this request's, never an older one's.
			if st.pendingForwardEst > 0 {
				st.lastForwardEst = st.pendingForwardEst
			}
			st.calibrationReset = false
		}
	}
	// Neither read nor write means this response was served without touching
	// the cache at all. The first miss after our own new fold is expected (the
	// rewrite broke the prefix), so it must not count toward the no-read streak.
	if totals.CacheReadInputTokens == 0 && totals.CacheCreationInputTokens == 0 {
		if st.live.expectCacheRebuild {
			st.live.lastCacheState = fold.CacheExpectedMiss
			st.live.noReadStreak = 0
			st.live.expectCacheRebuild = false
		} else {
			st.live.noReadStreak++
			st.live.lastCacheState = fold.CacheUnconfirmedMiss
			if st.live.noReadStreak >= fold.ColdNoReadStreak && actual > 0 {
				st.live.lastCacheState = fold.CacheCold
			}
		}
	} else {
		st.live.lastCacheState = fold.CacheHot
		st.live.noReadStreak = 0
		st.live.expectCacheRebuild = false
	}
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
