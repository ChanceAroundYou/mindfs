package proxy

import (
	"path/filepath"
	"time"

	"mindfs/server/internal/agent/fold"
)

// foldLedgerPending is one folded request whose ledger line is not written yet:
// the rewrite cost is only known once the response stream has ended.
type foldCacheSnapshot struct {
	available     bool
	contextTokens int
	creation      int
	read          int
	missingReason string
}

type foldLedgerPending struct {
	project               bool
	sessionKey, upstream  string
	readBacks             fold.FirstForwardReadStats
	harness               string
	mode                  string
	reqBytes              int
	forwardedBytes        int
	reqTokens             int
	forwardTokens         int
	result                foldResult
	elapsed               time.Duration
	cacheBefore           foldCacheSnapshot
	completeCacheCounters bool
	strictCacheCounters   bool
	legacyUsageMask       bool
	// afterMissingReason is supplied by the route when the response was not
	// scanned (for example Content-Encoding), so the ledger records why the
	// after snapshot is unknown instead of a generic missing label.
	afterMissingReason string
}

// newFoldLedgerPending captures the sizes a fold event will report. Returns nil
// when no ledger is configured, so the request path pays nothing for it.
func (s *Server) newFoldLedgerPending(harness, mode string, originalBytes, forwardedBytes, reqTokens, forwardTokens int, result foldResult, elapsed time.Duration) *foldLedgerPending {
	if s.harnessRuntimeFor(harness).ledger == nil {
		return nil
	}
	return &foldLedgerPending{
		harness:        harness,
		mode:           mode,
		reqBytes:       originalBytes,
		forwardedBytes: forwardedBytes,
		reqTokens:      reqTokens,
		forwardTokens:  forwardTokens,
		result:         result,
		elapsed:        elapsed,
	}
}

// cacheSnapshot captures the previous observed response's cache counters before
// this request changes them. Unknown is explicit: no sample is not zero.
func (s *Server) cacheSnapshot(token string) foldCacheSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.sessions[token]
	if !ok {
		return foldCacheSnapshot{missingReason: fold.UsageMissingNotObserved}
	}
	if st.live.cacheUnknown || (st.live.lastCacheFields != cacheFieldsNone && st.live.lastCacheContext == 0) {
		reason := st.live.cacheMissingReason
		if reason == "" {
			reason = fold.UsageMissingNotObserved
		}
		return foldCacheSnapshot{missingReason: reason}
	}
	return foldCacheSnapshot{
		available:     true,
		contextTokens: st.live.lastCacheContext,
		creation:      st.live.lastCacheCreation,
		read:          st.live.lastCacheRead,
	}
}

func cacheSnapshotFromUsage(usage fold.Usage, missingReason string) foldCacheSnapshot {
	if usage.Source == fold.UsageSourceResponse {
		return foldCacheSnapshot{
			available:     true,
			contextTokens: usage.ContextTokens,
			creation:      usage.CacheWrite,
			read:          usage.CacheRead,
		}
	}
	reason := usage.MissingReason
	if reason == "" {
		reason = missingReason
	}
	if reason == "" {
		reason = fold.UsageMissingNoUsageBlock
	}
	return foldCacheSnapshot{missingReason: reason}
}

// Snapshot after tool read signals and before dispatch. A response can
// outlive its owner, including re-registration under the same transport key.
func (s *Server) captureLedger(owner *sessionState, pending *foldLedgerPending) fold.FirstForwardReadStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads := owner.firstForwardReads.Clone()
	if owner.turnArchive != nil {
		reads = owner.turnArchive.ReadStats()
	}
	if pending != nil {
		pending.project = owner.turnArchive != nil
		pending.sessionKey = owner.sessionKey
		pending.readBacks = reads
		pending.upstream = owner.realBaseURL
	}
	return reads
}

func (s *Server) writeFoldLedger(token string, pending *foldLedgerPending, totals usageTotals) {
	if pending == nil {
		return
	}
	pending.legacyUsageMask = !totals.fieldsObserved
	pending.strictCacheCounters = totals.fieldsObserved
	pending.completeCacheCounters = totals.HasUsageFields()
	usage := fold.Usage{
		Source:        fold.UsageSourceMissing,
		RewriteTokens: -1,
		MissingReason: fold.UsageMissingNoUsageBlock,
	}
	if totals.Seen {
		// Messages reports three disjoint counters; a rewrite costs the fresh
		// input plus whatever was written to cache.
		usage = fold.Usage{
			ContextTokens: totals.ContextTokens(),
			CacheRead:     totals.CacheReadInputTokens,
			CacheWrite:    totals.CacheCreationInputTokens,
			Output:        totals.OutputTokens,
			RewriteTokens: totals.InputTokens + totals.CacheCreationInputTokens,
			Source:        fold.UsageSourceResponse,
		}
	} else if pending.afterMissingReason != "" {
		usage.MissingReason = pending.afterMissingReason
	}
	s.writeFoldLedgerUsage(token, pending, usage, pending.upstream)
}

// writeFoldLedgerUsage appends the pending line from a normalized usage block,
// which is what lets both wire formats share one ledger shape. upstreamBase is
// the URL the request was actually forwarded to; it is what decides whether the
// counters are the provider's own or a relay's (see usageProvenance).
func (s *Server) writeFoldLedgerUsage(_ string, pending *foldLedgerPending, usage fold.Usage, upstreamBase string) {
	if pending == nil {
		return
	}
	rt := s.harnessRuntimeFor(pending.harness)
	if rt.ledger == nil {
		return
	}
	sessionKey := pending.sessionKey
	if pending.upstream != "" {
		upstreamBase = pending.upstream
	}
	if sessionKey == "" {
		return
	}
	rewrite := usage.RewriteTokens
	source := usage.Source
	if source == "" {
		source = fold.UsageSourceMissing
		rewrite = -1
	}
	if usage.MissingReason == "" && pending.afterMissingReason != "" {
		usage.MissingReason = pending.afterMissingReason
	}
	usageComplete := !pending.strictCacheCounters || pending.completeCacheCounters || pending.legacyUsageMask || usage.CacheWrite > 0
	// The three stored counters are disjoint (fresh input, cache write, cache
	// read), so the fresh part is what is left after both cache paths.
	fresh := usage.ContextTokens - usage.CacheRead - usage.CacheWrite
	if fresh < 0 {
		fresh = 0
	}
	entry := fold.LedgerEntry{
		TS:                             time.Now().Unix(),
		Mode:                           pending.mode,
		ReqBytes:                       pending.reqBytes,
		FoldedBytes:                    pending.forwardedBytes,
		SavedBytes:                     pending.reqBytes - pending.forwardedBytes,
		ReqTokensEst:                   pending.reqTokens,
		ForwardTokensEst:               pending.forwardTokens,
		UncompactedBytes:               pending.reqBytes,
		UncompactedTokensEst:           pending.reqTokens,
		WireNetSavedBytes:              pending.reqBytes - pending.forwardedBytes,
		WireNetSavedTokensEst:          pending.reqTokens - pending.forwardTokens,
		Blocks:                         pending.result.foldedBlocks,
		NewBlocks:                      pending.result.newBlocks,
		NewTokensEst:                   pending.result.newTokens,
		TokensEst:                      pending.result.foldedTokens,
		Skipped:                        pending.result.skipped,
		ArchiveErrors:                  pending.result.archiveFailures,
		FoldMS:                         pending.elapsed.Milliseconds(),
		RewriteTokens:                  rewrite,
		UsageInput:                     fresh,
		UsageOutput:                    usage.Output,
		UsageCacheCreation:             usage.CacheWrite,
		UsageCacheRead:                 usage.CacheRead,
		UsageSource:                    source,
		UsageMissingReason:             usage.MissingReason,
		UsageProvenance:                usageProvenance(source, upstreamBase),
		NewNetSavingsTokens:            pending.result.newNetTokens,
		StickyNetSavingsTokens:         pending.result.stickyNetTokens,
		PendingNetSavingsTokens:        pending.result.pendingNetTokens,
		PendingCandidates:              pending.result.pendingCandidates,
		PolicyReason:                   pending.result.policyReason,
		DelayReason:                    pending.result.delayReason,
		EarliestModifiedOffset:         pending.result.earliestModified,
		RequestsSinceCommit:            pending.result.requestsSinceCommit,
		BatchInterval:                  pending.result.batchInterval,
		FallbackTargetTokens:           pending.result.fallbackTarget,
		WindowTokens:                   pending.result.window,
		WindowEmergencyTokens:          pending.result.windowEmergencyTokens,
		SelectionStrategy:              pending.result.selectionStrategy,
		SelectionEvaluations:           pending.result.selectionEvaluations,
		SelectionMicros:                pending.result.selectionMicros,
		EstimatedRebuildTokens:         pending.result.estimatedRebuildTokens,
		EstimatedRebuildSource:         pending.result.estimatedRebuildSource,
		EstimatedRebuildEarliestOffset: pending.result.estimatedRebuildEarliest,
		EstimatedNetBenefitTokens:      pending.result.estimatedNetBenefitTokens,
	}
	if pending.result.firstForward != nil {
		ff := *pending.result.firstForward
		ff.ReadBacks = pending.readBacks
		entry.FirstForward = &ff
	}
	observedRebuild := -1
	observedSource := "usage_missing"
	if source == fold.UsageSourceResponse && rewrite >= 0 && (usageComplete || usage.ContextTokens > 0) {
		observedRebuild = rewrite
		observedSource = "response_usage"
	}
	entry.ObservedRebuildTokens = observedRebuild
	entry.ObservedRebuildSource = observedSource
	if source == fold.UsageSourceResponse {
		entry.NonCachedInputTokens = fresh
		entry.NonCachedInputSource = "response_usage"
		if pending.result.changed() {
			cacheWrite := usage.CacheWrite
			if cacheWrite < 0 {
				cacheWrite = 0
			}
			if cacheWrite > 0 || usageComplete {
				entry.AttributedRebuildTokens = cacheWrite
				entry.AttributedRebuildSource = "cache_creation"
			} else {
				entry.AttributedRebuildTokens = -1
				entry.AttributedRebuildSource = "missing_fields"
			}
		} else {
			entry.AttributedRebuildTokens = 0
			entry.AttributedRebuildSource = "not_rewritten"
		}
	} else {
		entry.NonCachedInputTokens = -1
		entry.NonCachedInputSource = "usage_missing"
		entry.AttributedRebuildTokens = -1
		entry.AttributedRebuildSource = "usage_missing"
	}
	before := pending.cacheBefore
	after := cacheSnapshotFromUsage(usage, pending.afterMissingReason)
	entry.CacheBeforeAvailable = before.available
	entry.CacheBeforeContextTokens = before.contextTokens
	entry.CacheBeforeCacheCreation = before.creation
	entry.CacheBeforeCacheRead = before.read
	entry.CacheBeforeMissingReason = before.missingReason
	entry.CacheAfterAvailable = after.available
	entry.CacheAfterContextTokens = after.contextTokens
	entry.CacheAfterCacheCreation = after.creation
	entry.CacheAfterCacheRead = after.read
	entry.CacheAfterMissingReason = after.missingReason
	// The ledger is a diagnostic; a failed write must not fail the turn.
	if err := rt.ledger.Write(sessionKey, entry); err == nil && pending.project {
		s.noteProjectSavings(sessionKey, entry)
	}
}

// SessionFoldUsage returns the raw ledger rows for a session. The context chip
// only needs the summary; the completion record (Task 13) needs each row's
// timestamp to cut a run window, which a summary no longer carries.
func (s *Server) SessionFoldUsage(sessionKey string) []fold.LedgerEntry {
	if sessionKey == "" {
		return nil
	}
	s.mu.Lock()
	host := ""
	for _, st := range s.sessions {
		if st.sessionKey != sessionKey || st.harness == "" {
			continue
		}
		if host != "" && host != st.harness {
			s.mu.Unlock()
			return nil
		}
		host = st.harness
	}
	s.mu.Unlock()
	if host != "" {
		if rt := s.harnessRuntimeFor(host); rt.ledger != nil {
			return rt.ledger.Read(sessionKey)
		}
		return nil
	}
	// Restarted or closed sessions have no binding. Probe known ledger paths
	// read-only without constructing an engine or creating an archive.
	var records []fold.LedgerEntry
	for name := range registeredHosts {
		store := s.ledger
		if name != harnessClaude {
			cfg := s.liveCompact.ForHarness(name)
			if !cfg.ArchiveEnabled || cfg.ArchiveDir == "" {
				continue
			}
			store = fold.NewLedgerStore(filepath.Join(cfg.ArchiveDir, name, fold.LedgerDirName))
		}
		if store == nil {
			continue
		}
		if rows := store.Read(sessionKey); len(rows) > 0 {
			if len(records) > 0 {
				return nil
			}
			records = rows
		}
	}
	return records
}

// SessionContextSaving returns the ledger summary for a session. It is the
// read path behind the "context" chip, and it is safe to call for a session
// that has never folded (returns a zero summary).
func (s *Server) SessionContextSaving(sessionKey string) fold.ContextSaving {
	return fold.SummarizeLedger(s.SessionFoldUsage(sessionKey))
}
