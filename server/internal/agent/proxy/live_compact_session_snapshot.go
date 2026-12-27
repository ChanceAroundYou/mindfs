package proxy

import "mindfs/server/internal/agent/fold"

// lockFoldSession acquires the fold lock for the current record under token.
// If the token is re-registered while waiting, it releases and retries the new
// record so a request never runs against a replaced session. Returns nil for an
// unregistered token; callers then use the synthetic/session-less path.
func (s *Server) lockFoldSession(token string) *sessionState {
	s.mu.Lock()
	owner := s.sessions[token]
	s.mu.Unlock()
	if owner == nil {
		return nil
	}
	for {
		owner.foldMu.Lock()
		s.mu.Lock()
		cur := s.sessions[token]
		s.mu.Unlock()
		if cur == owner {
			return owner
		}
		owner.foldMu.Unlock()
		if cur == nil {
			return nil
		}
		owner = cur
	}
}

// currentSessionLocked reports whether the record is still the one registered
// for token. Caller holds s.mu.
func (s *Server) currentSessionLocked(token string, owner *sessionState) bool {
	if owner == nil {
		return false
	}
	return s.sessions[token] == owner
}

func (s *Server) previousEstimateFor(token string, owner *sessionState) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return 0
	}
	return owner.lastEstimate
}

// previousEstimate returns the previous request's pre-fold size. It must be
// read before noteRequestEstimate records this request, so the engine sees the
// same growth the observation line reports.
func (s *Server) previousEstimate(token string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	if !ok {
		return 0
	}
	return st.lastEstimate
}

// foldSession builds the kernel's view of this session's fold state. The
// commitment set and batch accumulation state are shared by pointer; the cold
// signals are copied in and the one the engine may change is written back by
// applyFoldSession.
func (s *Server) foldSession(token string) *fold.Session {
	s.mu.Lock()
	owner := s.sessions[token]
	s.mu.Unlock()
	return s.foldSessionFor(token, owner)
}

func (s *Server) foldSessionFor(token string, owner *sessionState) *fold.Session {
	commits := s.sessionFoldCommits(token)
	if commits == nil {
		commits = fold.NewCommits()
	}
	firstForward := s.sessionFirstForward(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return &fold.Session{Commits: commits, FirstForward: firstForward, Batch: fold.NewBatchState(0, false)}
	}
	if owner.generation == 0 {
		owner.generation = nextSessionGeneration()
	}
	if owner.live.batch == nil {
		owner.live.batch = fold.NewBatchState(owner.live.compactionEpoch, commits.Len() > 0)
	}
	if owner.live.cacheSampleEpoch != owner.live.compactionEpoch {
		owner.live.cacheSampleEpoch = owner.live.compactionEpoch
		owner.live.cacheUnknown = true
		owner.live.cacheMissingReason = "compaction_boundary"
		owner.live.lastCacheState = cacheStateUnobserved
		owner.live.noReadStreak = 0
		owner.live.lastCacheContext = 0
		owner.live.lastCacheRead = 0
		owner.live.lastCacheCreation = 0
		owner.live.lastCacheFields = cacheFieldsNone
		owner.live.lastCacheTTL = ""
		owner.live.lastCacheTTLSource = ""
		owner.live.expectCacheRebuild = false
	}
	snapshotContext := owner.live.lastContext
	snapshotCacheUnknown := owner.live.cacheUnknown
	if owner.live.lastCacheContext > 0 && !snapshotCacheUnknown {
		snapshotContext = owner.live.lastCacheContext
	}
	snapshot := &fold.Session{
		Commits:           commits,
		FirstForward:      firstForward,
		PendingColdFold:   owner.live.pendingColdFold,
		CompactedAt:       owner.live.pendingColdFoldAt,
		LastUsageAt:       owner.live.lastUsageAt,
		NoReadStreak:      owner.live.noReadStreak,
		LastContext:       snapshotContext,
		LastCacheRead:     owner.live.lastCacheRead,
		LastCacheCreation: owner.live.lastCacheCreation,
		CacheUnknown:      snapshotCacheUnknown,
		CacheState:        owner.live.cacheEvidence(),
		ContextEpoch:      owner.live.compactionEpoch,
		Generation:        owner.generation,
		Batch:             owner.live.batch,
		PrefixWarned:      owner.live.prefixWarned,
	}
	owner.live.attachFeedback(snapshot)
	return snapshot
}

// applyFoldSession writes back the state the engine owns decisions for.
func (s *Server) applyFoldSession(token string, session *fold.Session) {
	s.mu.Lock()
	owner := s.sessions[token]
	s.mu.Unlock()
	s.applyFoldSessionFor(token, owner, session)
}

func (s *Server) applyFoldSessionFor(token string, owner *sessionState, session *fold.Session) {
	if session == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return
	}
	// A compaction signal, unregister/re-register or another generation bump
	// happened while this snapshot was being decided: the old request must not
	// write its decision into the new generation.
	if session.ContextEpoch != owner.live.compactionEpoch || session.Generation != owner.generation {
		return
	}
	owner.live.pendingColdFold = session.PendingColdFold
	owner.live.prefixWarned = session.PrefixWarned
}

// sessionFoldAllowed is the request-path read of the same flag the observation
// worker uses.
func (s *Server) sessionFoldAllowed(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	return ok && st.foldAllowed
}

func (s *Server) sessionFoldAllowedFor(token string, owner *sessionState) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentSessionLocked(token, owner) && owner.foldAllowed
}
