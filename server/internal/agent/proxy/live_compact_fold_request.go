package proxy

import (
	"strings"
	"time"

	"mindfs/server/internal/agent/fold"
)

// The request-path entry point and the per-session calibrations it reads.
// Split out of live_compact_fold.go when that file crossed the 500-line hard
// limit; pure move, no behaviour change.

// foldRequest runs the fold on the request path and drops the ledger record.
// It exists for callers that only need the forwarded body; the handler uses
// foldRequestLedger so the fold's rewrite cost can be paired with the response
// usage and written to the ledger once the turn ends.
func (s *Server) foldRequest(token string, body []byte) ([]byte, foldResult, liveCompactGate) {
	out, result, _, gate := s.foldRequestLedger(token, body)
	return out, result, gate
}

// foldRequestLedger runs the fold on the request path. It returns the body to
// forward, the fold result, the ledger line still waiting for this turn's
// rewrite cost (nil when nothing was folded or no ledger is configured), and
// the rail decision (which the observation line logs so shadow can preview the
// same policy).
//
// The policy itself lives in the fold kernel; this function owns only what the
// kernel cannot know: the emergency brake, the session's fold permission, the
// per-session calibration pair, and the proxy-side session state the engine
// reads through fold.Session.
//
// Any error path returns the original body (I7).
func (s *Server) foldRequestLedger(token string, body []byte) ([]byte, foldResult, *foldLedgerPending, liveCompactGate) {
	return s.foldRequestLedgerFor(token, adapterAnthropic, body)
}

// foldRequestLedgerFor is foldRequestLedger for one wire format: the policy is
// the same for every harness, only the adapter that parses and splices differs.
func (s *Server) foldRequestLedgerFor(token, adapter string, body []byte) ([]byte, foldResult, *foldLedgerPending, liveCompactGate) {
	harness := harnessForAdapter(adapter)
	rt := s.harnessRuntimeFor(harness)
	cfg := rt.cfg
	if !cfg.Observes() {
		return body, foldResult{}, nil, liveCompactGate{}
	}
	// Serialise this session's decision, batch-state mutation and commit
	// bookkeeping. The lock is per session and is released when this function
	// returns, before the caller sends anything upstream: no cross-session lock
	// and no waiting on upstream while holding it.
	owner := s.lockFoldSession(token)
	if owner != nil {
		defer owner.foldMu.Unlock()
	}
	// Measured before folding: the rail compares like with like across turns,
	// and a post-fold estimate would shrink right after every event and mask
	// the next one.
	est := estimateByteTokens(body)
	previous := s.previousEstimateFor(token, owner)
	growth := s.noteRequestEstimateFor(token, owner, est)
	actual, forwardEst := s.sessionCalibrationFor(token, owner)
	measured := liveCompactGate{est: est, growth: growth}
	// Every path that returns `measured` forwards the body untouched (brake,
	// observe-only, scan failure). Report its real size instead of zeroed plan
	// stats so the log can tell "too large / unparsable to scan" apart from
	// "scanned, but nothing to fold".
	measured.plan.BodyBytes = len(body)
	measured.plan.ResultBytes = len(body)
	// The brake must stop the rewrite, not just the measurement. It is the only
	// way an operator can turn folding off without restarting the service, and
	// on this node the service restart is user-only.
	if s.liveCompactDisabled() {
		measured.decision = gateDisabled
		return body, foldResult{}, nil, measured
	}
	if !s.sessionFoldAllowedFor(token, owner) {
		measured.decision = gateObserveOnly
		return body, foldResult{}, nil, measured
	}
	start := time.Now()
	// Only mode=on with an archive may rewrite. Everything else rehearses the
	// same policy: shadow reports the decision and the savings a fold would
	// produce without touching a byte (design §12.6 观测).
	allowed := cfg.Mode == LiveCompactOn && rt.archive != nil
	session := s.foldSessionFor(token, owner)
	cacheBefore := s.cacheSnapshot(token)
	contextID := ""
	if index := strings.IndexByte(token, 0); index >= 0 {
		contextID = token[index+1:]
	}
	out, err := rt.engine.Fold(fold.Request{
		Body:           body,
		Session:        session,
		Now:            start,
		FoldAllowed:    allowed,
		Preview:        !allowed,
		LastEstimate:   previous,
		LastActual:     actual,
		LastForwardEst: forwardEst,
		ContextID:      contextID,
	})
	// The engine spends the PostCompact signal and may flip the alias warning;
	// both live on the proxy's session state.
	s.applyFoldSessionFor(token, owner, session)
	if err != nil {
		if out.Verdict.Reason == fold.GateScanFailed {
			logLiveCompactSkip(token, "scan")
		} else {
			logLiveCompactSkipDetails(token, "fold", err)
		}
		s.noteForwardEstimateFor(token, owner, est)
		measured.decision = out.Verdict.Reason
		return body, foldResult{}, nil, measured
	}
	if out.GuardUnknownModel {
		s.warnUnknownModelOnce(token, out.Model)
	}
	gate := gateFromOutcome(out, growth)
	if !allowed {
		// Shadow forwards the body untouched: its estimate is the measured one.
		s.noteForwardEstimateFor(token, owner, est)
		return body, foldResult{}, nil, gate
	}
	result := foldResultFromOutcome(out)
	s.recordFirstForwardToolSignals(token, result.firstForward)
	if out.NewBlocks > 0 {
		s.noteFoldRewrite(token)
	}
	if out.Folded {
		logLiveCompactFold(token, result, gate.decision, time.Since(start))
		pending := s.newFoldLedgerPending(harness, cfg.Mode, len(body), len(out.Body), est, estimateByteTokens(out.Body), result, time.Since(start))
		if pending != nil {
			pending.cacheBefore = cacheBefore
		}
		// Sweep after committing, and protect what this node still points at.
		// Without the protection set, disk pressure would delete an archive
		// whose pointer is already inside the model's context; the block would
		// then silently unfold and the whole folded prefix would be resent.
		rt.archive.SweepProtected(time.Now(), s.referencedArchives())
		forwarded := est - result.foldedTokens
		if result.firstForward != nil && result.firstForward.Blocks > 0 {
			forwarded = estimateByteTokens(out.Body)
		}
		if forwarded < 0 {
			forwarded = 0
		}
		s.noteForwardEstimateFor(token, owner, forwarded)
		return out.Body, result, pending, gate
	}
	// No rewrite happened. Keep the historical "no ledger row unless something
	// was folded" behaviour, except when an archive attempt failed: the
	// first-forward ledger is where that rollback reason must be auditable.
	if result.firstForward != nil && result.firstForward.ArchiveFailures > 0 {
		pending := s.newFoldLedgerPending(harness, cfg.Mode, len(body), len(body), est, est, result, time.Since(start))
		if pending != nil {
			pending.cacheBefore = cacheBefore
		}
		s.noteForwardEstimateFor(token, owner, est)
		return body, result, pending, gate
	}
	s.noteForwardEstimateFor(token, owner, est)
	return body, result, nil, gate
}

// foldEngineFor returns one harness's engine. An engine holds its adapter and
// its configuration, and the adapter is the only protocol-aware part; the two
// transports reach it through different routes — Claude Code's
// `/p/{token}/...` (Messages) and Codex's `/c/{provider}/...` (Responses).
func (s *Server) foldEngineFor(harness string) *fold.Engine {
	return s.harnessRuntimeFor(harness).engine
}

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
	return &fold.Session{
		Commits:           commits,
		FirstForward:      firstForward,
		PendingColdFold:   owner.live.pendingColdFold,
		CompactedAt:       owner.live.pendingColdFoldAt,
		LastUsageAt:       owner.live.lastUsageAt,
		NoReadStreak:      owner.live.noReadStreak,
		LastContext:       owner.live.lastContext,
		LastCacheRead:     owner.live.lastCacheRead,
		LastCacheCreation: owner.live.lastCacheCreation,
		CacheUnknown:      owner.live.cacheUnknown,
		ContextEpoch:      owner.live.compactionEpoch,
		Generation:        owner.generation,
		Batch:             owner.live.batch,
		PrefixWarned:      owner.live.prefixWarned,
	}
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
			st.live.expectCacheRebuild = false
		} else {
			st.live.noReadStreak++
		}
	} else {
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

// sessionFoldCommits returns the session's commitment set, creating it on first
// use. In mode=on the set restores the session's persisted commitments, so a
// proxy restart does not unfold the prefix.
//
// Loading the commit log happens outside the server lock: it is a small file
// read, but it is still disk I/O and must not block other sessions' requests.
func (s *Server) sessionFoldCommits(token string) *foldCommits {
	s.mu.Lock()
	st, ok := s.sessions[token]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if st.commits != nil {
		commits := st.commits
		s.mu.Unlock()
		return commits
	}
	sessionKey := st.sessionKey
	harness := st.harness
	s.mu.Unlock()

	commits := newFoldCommitsFor(s.commitLogFor(harness, sessionKey))

	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok = s.sessions[token]
	if !ok {
		return nil
	}
	if st.commits == nil {
		st.commits = commits
	}
	return st.commits
}

// sessionFirstForward returns the Phase 3 per-session state, restoring its
// persisted log on first use. Shadow mode never creates one. readMu serialises
// initialisation against concurrent read-back events so a disk load cannot
// overwrite counters that were just recorded in memory.
func (s *Server) sessionFirstForward(token string) *fold.FirstForwardState {
	for {
		s.mu.Lock()
		st, ok := s.sessions[token]
		if !ok {
			s.mu.Unlock()
			return nil
		}
		if st.firstForward != nil {
			state := st.firstForward
			s.mu.Unlock()
			return state
		}
		sessionKey := st.sessionKey
		harness := st.harness
		s.mu.Unlock()

		st.readMu.Lock()
		s.mu.Lock()
		if s.sessions[token] != st {
			s.mu.Unlock()
			st.readMu.Unlock()
			continue
		}
		if st.firstForward != nil {
			state := st.firstForward
			s.mu.Unlock()
			st.readMu.Unlock()
			return state
		}
		s.mu.Unlock()

		var log *fold.FirstForwardLog
		var readStats fold.FirstForwardReadStats
		if rt := s.harnessRuntimeFor(harness); rt.cfg.Mode == LiveCompactOn && rt.archive != nil {
			log = fold.NewFirstForwardLog(rt.archive.Dir(), sessionKey)
			readStats = fold.LoadFirstForwardReadStats(rt.archive.Dir(), sessionKey)
		}
		state := fold.NewFirstForwardState(log)
		state.RestoreReadSignals(readStats)

		s.mu.Lock()
		if s.sessions[token] != st {
			s.mu.Unlock()
			st.readMu.Unlock()
			continue
		}
		if st.firstForward == nil {
			st.firstForward = state
			st.firstForwardReads = readStats
		}
		result := st.firstForward
		s.mu.Unlock()
		st.readMu.Unlock()
		return result
	}
}

// commitLogFor returns where this session's commitments are persisted, or nil
// when they must not be. Shadow rehearses the policy without folding, so it
// must not write commitments; and without an archive there is nothing for a
// pointer to reference.
func (s *Server) commitLogFor(harness, sessionKey string) *commitLog {
	rt := s.harnessRuntimeFor(harness)
	if rt.cfg.Mode != LiveCompactOn || rt.archive == nil {
		return nil
	}
	return newCommitLog(rt.archive.Dir(), sessionKey)
}

// referencedArchives is the sweep protection set: every archive named by a
// live session's commitments. Commit logs on disk are added by the sweep
// itself, which knows the retention horizon.
func (s *Server) referencedArchives() map[string]struct{} {
	s.mu.Lock()
	sets := make([]*foldCommits, 0, len(s.sessions))
	for _, st := range s.sessions {
		if st.commits != nil {
			sets = append(sets, st.commits)
		}
	}
	s.mu.Unlock()

	out := make(map[string]struct{})
	for _, commits := range sets {
		for _, name := range commits.ProtectedNames() {
			out[name] = struct{}{}
		}
	}
	s.mu.Lock()
	ffs := make([]*fold.FirstForwardState, 0, len(s.sessions))
	for _, st := range s.sessions {
		if st.firstForward != nil {
			ffs = append(ffs, st.firstForward)
		}
	}
	s.mu.Unlock()
	for _, state := range ffs {
		for _, name := range state.ProtectedNames() {
			out[name] = struct{}{}
		}
	}
	return out
}
