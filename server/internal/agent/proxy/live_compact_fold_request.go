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
	out, result, pending, gate, _ := s.foldRequestLedgerForMetadata(token, adapter, body)
	return out, result, pending, gate
}

func (s *Server) foldRequestLedgerForMetadata(token, adapter string, body []byte) ([]byte, foldResult, *foldLedgerPending, liveCompactGate, metadataRequestContext) {
	return s.foldRoutedRequest(token, adapter, body, "")
}

func (s *Server) foldRoutedRequest(token, adapter string, body []byte, upstream string) ([]byte, foldResult, *foldLedgerPending, liveCompactGate, metadataRequestContext) {
	return s.foldForOwner(token, adapter, body, upstream, s.cacheSampleOwner(token))
}

// Pin the owner seen during routing. A replacement waiting on foldMu
// cannot inherit a request already read from the previous transport.
func (s *Server) foldForOwner(token, adapter string, body []byte, upstream string, owner *sessionState) ([]byte, foldResult, *foldLedgerPending, liveCompactGate, metadataRequestContext) {
	if owner == nil {
		return body, foldResult{}, nil, liveCompactGate{}, metadataRequestContext{}
	}
	owner.foldMu.Lock()
	defer owner.foldMu.Unlock()
	if s.cacheSampleOwner(token) != owner {
		return body, foldResult{}, nil, liveCompactGate{}, metadataRequestContext{}
	}
	host := owner.harness
	if host == "" {
		host = harnessClaude
	}
	mayFold := owner.foldAllowed
	if owner.turnArchive != nil {
		mayFold = s.projectCanFold(body, owner)
	}
	binding := registeredHosts.bind(host, adapter, mayFold)
	rt := s.harnessRuntimeFor(host)
	if binding.actions&observe == 0 || rt.engines[adapter] == nil || !rt.cfg.Observes() {
		return body, foldResult{}, nil, liveCompactGate{}, metadataRequestContext{binding: binding}
	}
	if upstream == "" {
		upstream = owner.realBaseURL
	}
	return s.foldBoundRequest(token, binding, body, owner, rt, upstream)
}

func (s *Server) foldBoundRequest(token string, binding hostBinding, body []byte, owner *sessionState, rt *harnessRuntime, upstream string) (forward []byte, resultOut foldResult, ledger *foldLedgerPending, verdict liveCompactGate, ctx metadataRequestContext) {
	harness, adapter, cfg := binding.host, binding.protocol, rt.cfg
	engine := rt.engines[adapter]
	if owner.turnArchive != nil {
		engine = engine.ForTurn(owner.turnArchive)
	}
	wireEstimate := estimateByteTokens(body)
	probe := s.startProjection(owner, binding, upstream, wireEstimate)
	metadataCtx := metadataContextFor(s, token)
	metadataCtx.binding = binding
	var economics foldEconomics
	var auxiliary bool
	var trace *fold.HistoryProbe
	if probe != nil {
		trace = &probe.trace
		trace.DisableFormat = s.historyFormatDisabled()
	}
	// Capture the exact forwarded size and session while foldMu still orders
	// requests. A late response must never bind to a replacement session.
	defer func() {
		verdict.forwardTokens = wireEstimate
		verdict.wireSavedBytes = len(body) - len(forward)
		ctx.sample = s.bindClassifiedSample(token, owner, verdict.forwardTokens, resultOut.newBlocks > 0, requestCacheTTL(forward, adapter), &auxiliary)
		if ctx.sample != nil {
			ctx.sample.protocol = adapter
		}
		if ctx.sample != nil && !ctx.sample.auxiliary {
			ctx.sample.economics = economics
			if probe != nil {
				probe.predict(engine, verdict)
				ctx.sample.probe = probe
			}
			if ledger != nil || ctx.sessionBucket != "" {
				ctx.readBacks = s.captureLedger(owner, ledger)
			}
		}
		if ctx.sample != nil && !ctx.sample.auxiliary && s.metadata != nil {
			ctx.sequence = s.metadata.issueSequence()
		}
	}()
	// Measured before folding: the rail compares like with like across turns,
	// and a post-fold estimate would shrink right after every event and mask
	// the next one.
	est := wireEstimate
	previous, growth, auxiliary := s.recordMainEstimate(token, owner, est)
	actual, forwardEst := s.sessionCalibrationFor(token, owner)
	sessionWindow, _ := s.sessionWindowFor(token, owner)
	resolved := engine.ResolveWindow(fold.Request{ContextWindowTokens: sessionWindow}, "")
	measured := liveCompactGate{est: est, growth: growth, window: resolved.Tokens, windowSource: resolved.Source}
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
		return body, foldResult{}, nil, measured, metadataCtx
	}
	if auxiliary || !binding.actions.rewrite() {
		measured.decision = gateObserveOnly
		return body, foldResult{}, nil, measured, metadataCtx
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
	out, err := engine.Fold(fold.Request{
		HistoryProbe:         trace,
		Body:                 body,
		Session:              session,
		Now:                  start,
		FoldAllowed:          allowed,
		Preview:              !allowed,
		ObservePolicyShadows: metadataCtx.sessionBucket != "",
		LastEstimate:         previous,
		LastActual:           actual,
		LastForwardEst:       forwardEst,
		ContextWindowTokens:  sessionWindow,
		ContextID:            contextID,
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
		if out.SelectionEvaluations > 0 || out.PolicyShadows != nil {
			measured = gateFromOutcome(out, growth)
		} else {
			measured.decision = out.Verdict.Reason
		}
		return body, foldResult{}, nil, measured, metadataCtx
	}
	if out.GuardUnknownModel {
		s.warnUnknownModelOnce(token, out.Model)
	}
	gate := gateFromOutcome(out, growth)
	if !allowed {
		// Learn only from the unmodified input, never charge a simulated
		// commit or confirm imaginary reuse against upstream usage.
		if cfg.Mode == LiveCompactShadow && out.FoldedBlocks == 0 {
			economics = foldEconomics{enabled: true, stamp: out.Prefix}
		}
		// Shadow forwards the body untouched: its estimate is the measured one.
		s.noteForwardEstimateFor(token, owner, est)
		return body, foldResult{}, nil, gate, metadataCtx
	}
	economics = economicsFor(out)
	result := foldResultFromOutcome(out)
	s.recordFirstForwardToolSignals(token, result.firstForward)
	if out.NewBlocks > 0 {
		s.noteFoldRewrite(token)
	}
	if out.Folded {
		logLiveCompactFold(token, result, gate.decision, time.Since(start))
		wireEstimate = out.ForwardEstimate
		if wireEstimate <= 0 {
			wireEstimate = estimateByteTokens(out.Body)
		}
		pending := s.newFoldLedgerPending(harness, cfg.Mode, len(body), len(out.Body), est, wireEstimate, result, time.Since(start))
		if pending != nil {
			pending.cacheBefore = cacheBefore
		}
		// Sweep after committing, and protect what this node still points at.
		// Without the protection set, disk pressure would delete an archive
		// whose pointer is already inside the model's context; the block would
		// then silently unfold and the whole folded prefix would be resent.
		if owner.turnArchive == nil {
			rt.archive.SweepProtectedLazy(time.Now(), s.referencedArchives)
		}
		forwarded := est - result.foldedTokens
		if result.firstForward != nil && result.firstForward.Blocks > 0 {
			forwarded = wireEstimate
		}
		if forwarded < 0 {
			forwarded = 0
		}
		s.noteForwardEstimateFor(token, owner, forwarded)
		return out.Body, result, pending, gate, metadataCtx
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
		return out.Body, result, pending, gate, metadataCtx
	}
	s.noteForwardEstimateFor(token, owner, est)
	return body, result, nil, gate, metadataCtx
}

// foldEngineFor returns one harness's engine. An engine holds its adapter and
// its configuration, and the adapter is the only protocol-aware part; the two
// transports reach it through different routes — Claude Code's
// `/p/{token}/...` (Messages) and Codex's `/c/{provider}/...` (Responses).
func (s *Server) foldEngineFor(harness string) *fold.Engine {
	p := registeredHosts[harness]
	if len(p.protocols) == 0 {
		return nil
	}
	return s.harnessRuntimeFor(harness).engines[p.protocols[0]]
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
	if harness == "" {
		harness = harnessClaude
	}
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
		if harness == "" {
			harness = harnessClaude
		}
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
