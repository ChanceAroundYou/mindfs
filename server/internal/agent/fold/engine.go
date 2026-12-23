package fold

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"
)

// The fold engine.
//
// One pass over a request: scan (adapter) → policy (rail, keep window, chunk
// budget) → render pointers → archive originals → splice (adapter) → verify
// the rewritten body still describes the same conversation → commit.
//
// Every failure returns the original body. A fold is an optimisation; a
// request that cannot be folded must still be forwarded exactly as the harness
// sent it (I7).

// ErrVerifyFailed means the rewritten body no longer describes the same
// conversation — a scanner or splice bug. The caller must forward the original.
var ErrVerifyFailed = errors.New("live-compact: fold verification failed")

// Outcome is what one Fold call did.
type Outcome struct {
	// Body is the rewritten request, or the original body when nothing was
	// folded or anything failed.
	Body   []byte
	Folded bool
	// FoldedBlocks, FoldedTokens, FoldedBytes describe what the forwarded body
	// replaces: sticky and newly committed together. They describe the body,
	// not this request's decisions.
	FoldedBlocks int
	FoldedTokens int
	FoldedBytes  int
	// StickyBlocks were folded because the session had already committed to
	// them; NewBlocks were committed by this request.
	StickyBlocks int
	NewBlocks    int
	// NewTokens is the estimated size of the blocks this request committed, so
	// the ledger can report "this turn folded 8.3k tokens" instead of only how
	// many blocks moved. Sticky blocks are not counted here.
	NewTokens int
	// NewNetTokens is the estimated token saving of newly committed blocks
	// after subtracting the encoded pointer card. StickyNetTokens is the same
	// figure for reused committed blocks; keeping them separate prevents a
	// sticky rewrite from being counted as new fold cost or new savings.
	NewNetTokens    int
	StickyNetTokens int
	// PendingNetTokens / PendingCandidates describe the active hot-cache
	// accumulation at decision time. EarliestModified is the minimum byte
	// offset of an applied replacement, or -1 when the body was untouched.
	PendingNetTokens     int
	PendingCandidates    int
	EarliestModified     int
	PolicyReason         string
	DelayReason          string
	RequestsSinceCommit  int
	BatchInterval        int
	NetSavingsThreshold  int
	FallbackTarget       int
	TriggerLatched       bool
	ColdTriggerLatched   bool
	Window               int
	WindowEmergencyToken int
	CacheUnknown         bool
	// Phase 2 selection diagnostics. Estimated fields are marked missing with
	// -1 and a source value; they are never presented as observations.
	SelectionStrategy         string
	SelectionEvaluations      int
	SelectionMicros           int64
	SelectionNanos            int64
	EstimatedRebuildTokens    int
	EstimatedRebuildSource    string
	EstimatedRebuildEarliest  int
	EstimatedNetBenefitTokens int
	// NewEarliestModified is the earliest offset among newly folded blocks
	// (sticky replacements excluded), or -1. It is the offset the Phase 2
	// rebuild estimate applies to.
	NewEarliestModified int
	// Plan is the body composition the planner saw: which bytes could never be
	// folded, and which it was willing to fold. Diagnostic only.
	Plan PlanStats
	// Skipped counts candidates that were eligible but not folded (decode
	// failure, multi-part content, archive failure, pointer not smaller).
	Skipped int
	// Candidates is how many blocks the planner was willing to fold. Zero means
	// the request had nothing to act on — which is what keeps a PostCompact cold
	// signal alive for the next request.
	Candidates int
	// ArchiveFailures counts blocks left alone because the archive write
	// failed. Non-zero means folding is degraded, not that the request is
	// wrong.
	ArchiveFailures int
	// Verdict is the gate decision, for the log. Block is true whenever Body is
	// the original.
	Verdict Verdict
	// Estimated is the pre-fold size of the request; Projected is the rail
	// input in upstream tokens when calibration is available.
	Estimated  int
	Projected  int
	Cold       bool
	ColdReason string
	// Model is the model id the adapter read from the body, for log lines that
	// need to name it (the unknown-alias warning).
	Model string
	// GuardUnknownModel is set when the adapter could not classify the request's
	// model. The caller owns the per-session dedupe of the log line.
	GuardUnknownModel bool
	// FirstForward is the Phase 3 first-forward accounting, separate from the
	// historical Folded*/New* counters above.
	FirstForward *FirstForwardLedger
}

// Engine folds one harness's requests. It is safe for concurrent use as long as
// each request passes its own Session and the caller serialises Session access.
type Engine struct {
	cfg     Config
	adapter Adapter
	archive *ArchiveStore
	cache   *PointerCache
}

// NewEngine builds an engine. archive may be nil only if the engine is never
// asked to fold (it then reports observe-only); cache may be nil, in which case
// nothing is cached.
func NewEngine(cfg Config, a Adapter, archive *ArchiveStore, cache *PointerCache) *Engine {
	return &Engine{cfg: cfg, adapter: a, archive: archive, cache: cache}
}

// Fold runs the policy for one request.
func (e *Engine) Fold(req Request) (Outcome, error) {
	if req.Now.IsZero() {
		req.Now = time.Now()
	}
	out := Outcome{
		Body:                      req.Body,
		EarliestModified:          -1,
		EstimatedRebuildTokens:    -1,
		EstimatedRebuildEarliest:  -1,
		EstimatedNetBenefitTokens: -1,
		NewEarliestModified:       -1,
	}
	if e.adapter == nil {
		out.Verdict = Verdict{Block: true, Reason: GateObserveOnly}
		return out, nil
	}
	conv, err := e.adapter.Scan(req.Body)
	if err != nil {
		out.Estimated = EstimateByteTokens(req.Body)
		out.Verdict = Verdict{Block: true, Reason: GateScanFailed}
		return out, fmt.Errorf("live-compact: scan: %w", err)
	}
	out.Estimated = conv.Estimated
	out.Model = conv.Model
	if out.Estimated <= 0 {
		out.Estimated = EstimateByteTokens(req.Body)
	}
	if conv.Refuse != "" {
		// The adapter knows something about this body that makes a rewrite
		// wrong regardless of size — a stored conversation, for example.
		out.Verdict = Verdict{Block: true, Reason: conv.Refuse}
		return out, nil
	}
	if req.Session == nil || (!req.FoldAllowed && !req.Preview) {
		out.Verdict = Verdict{Block: true, Reason: GateObserveOnly}
		return out, nil
	}
	out.CacheUnknown = req.Session.CacheUnknown
	hasCommits := req.Session.Commits != nil && req.Session.Commits.Len() > 0
	batch := req.Session.Batch
	if batch == nil {
		batch = NewBatchState(req.Session.ContextEpoch, hasCommits)
		req.Session.Batch = batch
	} else if batch.Epoch != req.Session.ContextEpoch {
		batch.Reset(req.Session.ContextEpoch, hasCommits)
	}
	// Every scanned request advances the interval clock, whether or not it has
	// foldable candidates. A verified new commit resets it in NoteNewCommit.
	batch.RequestsSinceCommit++
	if e.archive == nil && !req.Preview {
		out.Verdict = Verdict{Block: true, Reason: GateObserveOnly}
		return out, nil
	}

	// A rewrite is a client-side edit. On a preserved-thinking model it
	// invalidates every later thinking block, so the guard runs before
	// anything is planned.
	guard := e.adapter.Guard(conv.Model, e.cfg)
	out.GuardUnknownModel = guard.UnknownModel
	if guard.Block {
		reason := guard.Reason
		if reason == "" {
			reason = GatePrefixGuard
		}
		out.Verdict = Verdict{Block: true, Reason: reason}
		return out, nil
	}

	var ff firstForwardPassResult
	if e.cfg.FirstForwardOn() {
		state := req.Session.FirstForward
		if state == nil {
			state = NewFirstForwardState(nil)
			if !req.Preview {
				req.Session.FirstForward = state
			}
		}
		ff = e.firstForwardPass(req, conv, state, req.Preview)
		out.FirstForward = ff.ledger
	}

	candidates, planStats := Plan(req.Body, conv, e.cfg, req.Session.Commits)
	if ff.state != nil {
		filtered := candidates[:0]
		for _, candidate := range candidates {
			_, pending := ff.keys[candidate.Key]
			if pending || ff.state.Has(candidate.Key) || ff.state.Preserved(candidate.Key) {
				continue
			}
			// A first-forward attempt that explicitly kept a block verbatim
			// (archive failure, not-smaller, decode failure) must not be
			// silently rewritten by historical folding in the same request.
			// Below-threshold and uncertain blocks keep their historical
			// eligibility so Phase 1/2 behaviour is unchanged.
			if keepReason, kept := ff.state.KeepReason(candidate.Key); kept &&
				keepReason != FirstForwardPreserveUnknown &&
				keepReason != FirstForwardFallbackBelowThreshold {
				continue
			}
			filtered = append(filtered, candidate)
		}
		candidates = filtered
	}
	out.Candidates = len(candidates)
	out.Plan = planStats
	var skipped int
	cold, coldReason := e.coldDecision(req)
	out.Cold, out.ColdReason = cold, coldReason
	if len(candidates) > 0 {
		// The signal describes the compaction, not this request: spending it on
		// a request with nothing foldable would lose the one moment a fold is
		// free.
		req.Session.PendingColdFold = false
	}

	growth := 0
	if req.LastEstimate > 0 && out.Estimated > req.LastEstimate {
		growth = out.Estimated - req.LastEstimate
	}
	estimate := Estimate{Est: out.Estimated, Growth: growth, Actual: req.LastActual, ForwardEst: req.LastForwardEst}

	if req.Preview {
		return e.preview(req, conv, candidates, estimate, cold, coldReason, out), nil
	}

	// Pass 1: committed blocks are folded unconditionally. This is what makes
	// the fold boundary monotone across turns (I8).
	//
	// Committed in an earlier process are not in the key set yet: their keys are
	// maphash values and cannot be persisted, so they are matched here by
	// archive name, which costs one render (cached from then on).
	restoring := req.Session.Commits.RestoredCount() > 0
	var replacements []Replacement
	used := make([]bool, len(candidates))
	stickyTokens := 0
	for index, candidate := range candidates {
		if !candidate.Committed && !restoring {
			continue
		}
		rendered, skip := e.render(req.Body, candidate)
		if skip != renderOK {
			skipped++
			if skip == renderSkipArchive {
				out.ArchiveFailures++
			}
			continue
		}
		if !candidate.Committed && !req.Session.Commits.Adopt(candidate.Key, filepath.Base(rendered.path)) {
			// A restored name that does not match: leave it to pass 2 like any
			// other uncommitted candidate.
			continue
		}
		used[index] = true
		replacements = append(replacements, rendered.replacement)
		out.StickyBlocks++
		out.FoldedBlocks++
		out.FoldedTokens += rendered.tokens
		out.FoldedBytes += rendered.textBytes
		out.StickyNetTokens += rendered.tokens - EstimateTokens(rendered.replacement.Literal)
		stickyTokens += rendered.tokens
	}
	if restoring {
		// Drop whatever could not be matched: those blocks are no longer in
		// this session's transcript. Keeping them would make every later
		// request pay for renders that can never match.
		req.Session.Commits.DropUnrestored()
	}

	// Pass 2: decide whether this request may commit new blocks. Upstream
	// calibration already reflects the sticky blocks (the previous request was
	// folded before it was sent), so the estimator subtraction only applies on
	// the fallback path.
	current := out.Estimated - stickyTokens
	if estimate.Actual > 0 {
		current = estimate.Actual
	}
	active := make(map[PointerCacheKey]int, len(candidates))
	probes := make([]candidateProbe, len(candidates))
	for index, candidate := range candidates {
		if used[index] || candidate.Committed {
			continue
		}
		if len(candidate.Result.Parts) > 0 {
			part := candidate.Result.Parts[0]
			probes[index].width = part.End - part.Start
		}
		if net, ok := e.probeNet(req.Body, candidate); ok {
			active[candidate.Key] = net
			probes[index].ok = true
			probes[index].net = net
		}
	}
	pendingNet, pendingCount := batch.ReplacePending(active)
	largeBlock := false
	for index, candidate := range candidates {
		if !used[index] && candidate.Result.Tokens >= e.cfg.LargeBlockTokens {
			largeBlock = true
			break
		}
	}
	profile := e.rebuildProfile(req.Body, conv, candidates, used)
	window := e.effectiveWindow(req, conv.Model)
	budget, decision := DecidePolicy(e.cfg, PolicyInput{
		Estimate:            estimate,
		Current:             current,
		Cold:                cold,
		ColdReason:          coldReason,
		LargeBlock:          largeBlock,
		Window:              window,
		PendingNet:          pendingNet,
		PendingCandidates:   pendingCount,
		RequestsSinceCommit: batch.RequestsSinceCommit,
		HasCommitted:        batch.HasCommitted,
		TriggerLatched:      batch.TriggerLatched,
		ColdTriggerLatched:  batch.ColdTriggerLatched,
		PreviousFallback:    batch.FallbackTarget,
	})
	batch.NotePolicyHysteresis(decision)
	decision.Candidates = len(candidates)
	out.Projected = decision.Projected
	out.PolicyReason = decision.PolicyReason
	out.DelayReason = decision.DelayReason
	out.PendingNetTokens = decision.PendingNetTokens
	out.PendingCandidates = decision.PendingCandidates
	out.RequestsSinceCommit = decision.RequestsSinceCommit
	out.BatchInterval = decision.BatchInterval
	out.NetSavingsThreshold = decision.NetSavingsThreshold
	out.FallbackTarget = decision.FallbackTarget
	out.TriggerLatched = decision.TriggerLatched
	out.ColdTriggerLatched = decision.ColdTriggerLatched
	out.Window = decision.Window
	out.WindowEmergencyToken = decision.WindowEmergencyToken

	var newKeys []PointerCacheKey
	var newPaths []string
	var newSizes []int
	newNet := 0
	if !budget.CommitNew {
		phase1SelectionDiagnostics(&out, e.cfg, req.Session, decision.PolicyReason)
	}
	if budget.CommitNew {
		selection := selectCandidates(e.cfg, req.Session, decision.PolicyReason, len(req.Body), candidates, used, probes, budget, profile)
		applySelection(&out, selection)
		if selection.Rejected {
			decision.Decision = GateBatchPending
			decision.PolicyReason = PolicyBatchPending
			decision.DelayReason = selection.DelayReason
			if decision.DelayReason == "" {
				decision.DelayReason = DelayRebuildCost
			}
			out.PolicyReason = decision.PolicyReason
			out.DelayReason = decision.DelayReason
		} else {
			var newReplacements []Replacement
			newBytes, newTokens := 0, 0
			renderCandidate := func(candidate Candidate) {
				rendered, skip := e.render(req.Body, candidate)
				if skip != renderOK {
					skipped++
					if skip == renderSkipArchive {
						out.ArchiveFailures++
					}
					return
				}
				if rendered.savedBytes < FoldMinBlockSavings {
					return
				}
				newReplacements = append(newReplacements, rendered.replacement)
				newKeys = append(newKeys, candidate.Key)
				newPaths = append(newPaths, filepath.Base(rendered.path))
				newSizes = append(newSizes, rendered.textBytes)
				newBytes += rendered.textBytes
				newTokens += rendered.tokens
				newNet += rendered.tokens - EstimateTokens(rendered.replacement.Literal)
			}
			if selection.Strategy == SelectionStrategyPhase1 {
				// Preserve Phase 1's exact chunked drain, including render-skip
				// accounting for blocks probeNet refuses.
				chunkBytes, chunks := 0, 1
				for index, candidate := range candidates {
					if used[index] {
						continue
					}
					width := candidate.Result.Parts[0].End - candidate.Result.Parts[0].Start
					if budget.MaxNewBytes > 0 && chunkBytes > 0 && chunkBytes+width > budget.MaxNewBytes {
						if chunks >= MaxChunksPerEvent {
							break
						}
						chunks++
						chunkBytes = 0
					}
					before := len(newReplacements)
					renderCandidate(candidate)
					if len(newReplacements) > before {
						chunkBytes += width
					}
				}
			} else {
				for _, index := range selection.Picked {
					renderCandidate(candidates[index])
				}
			}
			// A fold event that is too small, or whose rendered set no longer
			// meets the ordinary hot-cache net floor after archive/render
			// failures, does not justify a cache break. Drop the whole new set;
			// never go back to accumulate more.
			switch {
			case budget.MinNetTokens > 0 && newNet < budget.MinNetTokens:
				decision.Decision = GateBatchPending
				decision.PolicyReason = PolicyBatchPending
				decision.DelayReason = DelayBelowNetSavings
				out.PolicyReason = decision.PolicyReason
				out.DelayReason = decision.DelayReason
				newKeys, newPaths, newSizes = nil, nil, nil
				newNet = 0
			case budget.MinNewBytes > 0 && newBytes < budget.MinNewBytes:
				decision.Decision = GateNoBacklog
				newKeys, newPaths, newSizes = nil, nil, nil
				newNet = 0
			default:
				replacements = append(replacements, newReplacements...)
				out.NewBlocks += len(newReplacements)
				out.NewTokens += newTokens
				out.NewNetTokens = newNet
				out.FoldedBlocks += len(newReplacements)
				out.FoldedTokens += newTokens
				out.FoldedBytes += newBytes
				if len(newReplacements) > 0 {
					earliestNew := newReplacements[0].Span.Start
					for _, replacement := range newReplacements[1:] {
						if replacement.Span.Start < earliestNew {
							earliestNew = replacement.Span.Start
						}
					}
					out.NewEarliestModified = earliestNew
				}
				if selection.Strategy == SelectionStrategyNetBenefit && len(newReplacements) > 0 {
					actualEarliest := out.NewEarliestModified
					if rebuild, _, source, ok := estimateRebuildTokensWithProfile(len(req.Body), actualEarliest, req.Session, profile); ok {
						out.EstimatedRebuildTokens = rebuild
						out.EstimatedRebuildSource = source
						out.EstimatedRebuildEarliest = actualEarliest
						out.EstimatedNetBenefitTokens = newNet - rebuild
					}
				}
			}
		}
	}
	out.Skipped = skipped
	decision.WouldFoldTokens = out.FoldedTokens
	decision.WouldFoldBlocks = out.FoldedBlocks

	hadHistorical := len(replacements) > 0
	replacements = append(replacements, ff.replacements...)
	if len(replacements) == 0 {
		out.Verdict = Verdict{Block: true, Reason: decision.Decision}
		return out, nil
	}
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].Span.Start < replacements[j].Span.Start })
	if err := checkSpliceBounds(len(req.Body), replacements); err != nil {
		return e.abandon(&out, req.Body, decision.Decision), err
	}
	folded, err := e.adapter.Splice(req.Body, replacements)
	if err != nil {
		return e.abandon(&out, req.Body, decision.Decision), fmt.Errorf("live-compact: splice: %w", err)
	}
	// Validate the rewrite before it is allowed onto the wire. This is the one
	// place where a scanner bug would reach the upstream, so the check is cheap
	// and structural: same rounds, same call pairing.
	if err := verifyConversation(conv, folded, e.adapter); err != nil {
		return e.abandon(&out, req.Body, decision.Decision), err
	}
	// Only a verified rewrite may commit: otherwise a restart would treat
	// blocks as folded that the upstream never saw folded.
	req.Session.Commits.CommitAll(newKeys, newPaths, newSizes)
	if len(newKeys) > 0 {
		batch.NoteNewCommit(newKeys)
	}
	ff.commit()
	out.EarliestModified = replacements[0].Span.Start
	out.Body = folded
	out.Folded = true
	reason := decision.Decision
	if !hadHistorical {
		reason = GateFirstForward
	}
	out.Verdict = Verdict{Reason: reason}
	return out, nil
}

// effectiveWindow resolves the window for this request: an explicit
// client/transport value wins, then configured WindowTokens, then the
// adapter's model table. Zero stays unknown and never triggers an emergency.
func (e *Engine) effectiveWindow(req Request, model string) int {
	if req.WindowTokens > 0 {
		return req.WindowTokens
	}
	if e.cfg.WindowTokens > 0 {
		return e.cfg.WindowTokens
	}
	return e.adapter.Window(model)
}

// rebuildProfile builds the per-request block distribution used by the
// rebuild estimator. Adapters without block metadata keep the legacy linear
// estimate. Committed sticky blocks contribute their pointer weight instead of
// their original bytes, matching what the previous response was billed on.
func (e *Engine) rebuildProfile(body []byte, conv *Conversation, candidates []Candidate, used []bool) *rebuildProfile {
	if conv == nil || len(conv.Blocks) == 0 {
		return nil
	}
	profile := &rebuildProfile{body: body, blocks: conv.Blocks}
	for index, candidate := range candidates {
		if index >= len(used) || !used[index] || len(candidate.Result.Parts) == 0 {
			continue
		}
		net, ok := e.probeNet(body, candidate)
		if !ok {
			profile.unreliable = RebuildSourceDistributionUnknown
			return profile
		}
		tokens := candidate.Result.Tokens - net
		if tokens < 0 {
			tokens = 0
		}
		profile.sticky = append(profile.sticky, rebuildSticky{
			span:   candidate.Result.Parts[0],
			tokens: tokens,
		})
	}
	return profile
}
