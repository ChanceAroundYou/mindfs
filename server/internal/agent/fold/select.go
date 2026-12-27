package fold

import (
	"sort"
	"time"
)

// Phase 2 selection diagnostics. The values are intentionally string constants
// rather than enums so ledger rows stay readable without a lookup table.
const (
	SelectionStrategyPhase1     = "phase1"
	SelectionStrategyNetBenefit = "net-benefit"

	RebuildSourcePositionUsage  = "position_usage"
	RebuildSourceNoCacheData    = "no_cache_data"
	RebuildSourceNonHot         = "non_hot"
	RebuildSourcePhase1Override = "phase1_override"
	RebuildSourceNone           = "none"
)

// candidateProbe is the metadata selection needs for one candidate. It is
// computed once by the caller (the real path renders into the archive; the
// preview path only probes) so selection itself is pure arithmetic.
type candidateProbe struct {
	ok    bool
	net   int
	width int
}

// selectionItem is one selectable candidate in wire-position order.
type selectionItem struct {
	index  int
	start  int
	width  int
	net    int
	tokens int
}

// selectionResult is the deterministic answer shared by preview and execution.
type selectionResult struct {
	Strategy        string
	Picked          []int
	NetTokens       int
	Bytes           int
	Tokens          int
	Earliest        int
	RebuildTokens   int
	RebuildSource   string
	RebuildEarliest int
	NetBenefit      int
	Evaluations     int
	Rejections      SelectionRejections
	Duration        time.Duration
	Rejected        bool
	BelowMinBytes   bool
	DelayReason     string
}

func newSelectionResult(strategy, source string) selectionResult {
	return selectionResult{
		Strategy:        strategy,
		Earliest:        -1,
		RebuildTokens:   -1,
		RebuildSource:   source,
		RebuildEarliest: -1,
		NetBenefit:      -1,
	}
}

// cacheDataReliable reports whether the previous response gave enough cache
// data for the Phase 2 rebuild estimate. A missing sample is not zero, so
// CacheUnknown disables the estimate explicitly.
func cacheDataReliable(session *Session) bool {
	if session == nil || session.CacheUnknown || session.LastContext <= 0 {
		return false
	}
	return session.LastCacheRead+session.LastCacheCreation > 0
}

// estimateRebuildTokens maps the earliest modified byte offset to a token
// prefix using the previous observed context size. Only the cached part of that
// prefix is expected to be rebuilt; the uncached tail was already fresh input.
// It returns (rebuild, prefixTokens, ok). No model or pricing assumptions enter
// this calculation.
func estimateRebuildTokens(bodyLen, earliest int, session *Session) (int, int, bool) {
	if !cacheDataReliable(session) || bodyLen <= 0 {
		return 0, 0, false
	}
	if earliest < 0 {
		earliest = 0
	}
	if earliest > bodyLen {
		earliest = bodyLen
	}
	prefixTokens := (session.LastContext*earliest + bodyLen/2) / bodyLen
	if prefixTokens < 0 {
		prefixTokens = 0
	}
	if prefixTokens > session.LastContext {
		prefixTokens = session.LastContext
	}
	cached := session.LastCacheRead + session.LastCacheCreation
	if cached < 0 {
		cached = 0
	}
	if cached > session.LastContext {
		cached = session.LastContext
	}
	rebuild := cached - prefixTokens
	if rebuild < 0 {
		rebuild = 0
	}
	maxRebuild := session.LastContext - prefixTokens
	if maxRebuild < 0 {
		maxRebuild = 0
	}
	if rebuild > maxRebuild {
		rebuild = maxRebuild
	}
	return rebuild, prefixTokens, true
}

func fallbackSelectionSource(cfg Config, session *Session, policyReason string) string {
	if cfg.phase1Selection {
		return RebuildSourcePhase1Override
	}
	if policyReason != PolicyNetSavings {
		return RebuildSourceNonHot
	}
	if !cacheDataReliable(session) {
		return RebuildSourceNoCacheData
	}
	return RebuildSourceNone
}

// phase1SelectionDiagnostics fills the additive diagnostics when no new block
// selection ran (for example a sticky-only fold below the rail).
func phase1SelectionDiagnostics(out *Outcome, cfg Config, session *Session, policyReason string) {
	out.SelectionStrategy = SelectionStrategyPhase1
	out.SelectionEvaluations = 0
	out.SelectionMicros = 0
	out.SelectionNanos = 0
	out.EstimatedRebuildTokens = -1
	out.EstimatedRebuildSource = fallbackSelectionSource(cfg, session, policyReason)
	out.EstimatedRebuildEarliest = -1
	out.EstimatedNetBenefitTokens = -1
}

func applySelection(out *Outcome, sel selectionResult) {
	out.SelectionStrategy = sel.Strategy
	out.SelectionEvaluations = sel.Evaluations
	out.SelectionRejections = sel.Rejections
	out.SelectionMicros = sel.Duration.Microseconds()
	out.SelectionNanos = sel.Duration.Nanoseconds()
	out.EstimatedRebuildTokens = sel.RebuildTokens
	out.EstimatedRebuildSource = sel.RebuildSource
	out.EstimatedRebuildEarliest = sel.RebuildEarliest
	out.EstimatedNetBenefitTokens = sel.NetBenefit
}

// selectCandidates is the single Phase 2 selection entry point used by both
// preview and execution. Only ordinary hot-cache batches with reliable cache
// data use the net-benefit suffix search; every other policy and missing cache
// data keep the Phase 1 behavior.
func selectCandidates(cfg Config, session *Session, policyReason string, bodyLen int, candidates []Candidate, used []bool, probes []candidateProbe, budget Budget, profile *rebuildProfile) selectionResult {
	start := time.Now()
	items := buildSelectionItems(candidates, used, probes)
	res := selectItems(cfg, session, policyReason, bodyLen, items, budget, profile)
	res.Duration = time.Since(start)
	return res
}

func selectItems(cfg Config, session *Session, policyReason string, bodyLen int, items []selectionItem, budget Budget, profile *rebuildProfile) selectionResult {
	if policyReason == PolicyNetSavings && session != nil && session.DeferOrdinary && !cfg.phase1Selection {
		res := newSelectionResult(SelectionStrategyNetBenefit, RebuildSourceNone)
		res.Rejected, res.DelayReason = true, DelayRecentLoss
		return res
	}
	fallbackSource := fallbackSelectionSource(cfg, session, policyReason)
	if budget.rebuildWeight != 0 && (!cacheDataReliable(session) || session.CacheState != CacheHot || session.LastCacheRead <= 0) {
		res := newSelectionResult(SelectionStrategyNetBenefit, RebuildSourceNoCacheData)
		res.Rejected, res.DelayReason = true, DelayRebuildMissing
		return res
	}
	if policyReason != PolicyNetSavings || !cacheDataReliable(session) || cfg.phase1Selection {
		res := selectPhase1(items, budget)
		res.RebuildSource = fallbackSource
		return res
	}
	res := selectNetBenefit(items, bodyLen, session, budget, profile)
	if res.Rejected && res.RebuildSource == RebuildSourceNone {
		res.RebuildSource = fallbackSource
	}
	return res
}

func buildSelectionItems(candidates []Candidate, used []bool, probes []candidateProbe) []selectionItem {
	return buildSelectionItemsLimited(candidates, used, probes, len(candidates))
}

// The bounded shadow caller only needs to know when the active set exceeded
// its limit. Keep scanning prior sticky entries without allocating for them.
func buildSelectionItemsLimited(candidates []Candidate, used []bool, probes []candidateProbe, limit int) []selectionItem {
	items := make([]selectionItem, 0, min(limit, len(candidates)))
	for i, candidate := range candidates {
		if i < len(used) && used[i] {
			continue
		}
		if candidate.Committed || i >= len(probes) || !probes[i].ok {
			continue
		}
		if len(candidate.Result.Parts) == 0 {
			continue
		}
		part := candidate.Result.Parts[0]
		width := part.End - part.Start
		if width < FoldMinBlockSavings {
			continue
		}
		items = append(items, selectionItem{
			index:  i,
			start:  part.Start,
			width:  width,
			net:    probes[i].net,
			tokens: candidate.Result.Tokens,
		})
		if len(items) > limit {
			return items
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].start != items[j].start {
			return items[i].start < items[j].start
		}
		return items[i].index < items[j].index
	})
	return items
}

// selectPhase1 mirrors Phase 1's chunked drain: take candidates in wire order
// until MaxNewBytes per chunk and MaxChunksPerEvent chunks are reached. It is
// the fallback whenever Phase 2 lacks reliable cache data or the policy is not
// an ordinary hot-cache batch.
func selectPhase1(items []selectionItem, budget Budget) selectionResult {
	res := newSelectionResult(SelectionStrategyPhase1, RebuildSourceNone)
	chunkBytes := 0
	chunks := 0
	for _, item := range items {
		res.Evaluations++
		if budget.eventLimit > 0 && item.width > budget.eventLimit-res.Bytes {
			continue
		}
		if budget.MaxNewBytes > 0 && chunkBytes > 0 && chunkBytes+item.width > budget.MaxNewBytes {
			if chunks >= MaxChunksPerEvent {
				break
			}
			chunks++
			chunkBytes = 0
		}
		if chunks == 0 {
			chunks = 1
		}
		if res.Earliest < 0 {
			res.Earliest = item.start
		}
		res.Picked = append(res.Picked, item.index)
		chunkBytes += item.width
		res.Bytes += item.width
		res.Tokens += item.tokens
		res.NetTokens += item.net
	}
	if budget.MinNewBytes > 0 && res.Bytes < budget.MinNewBytes {
		res.BelowMinBytes = true
	}
	if budget.MinNetTokens > 0 && res.NetTokens < budget.MinNetTokens {
		res.Rejected = true
		res.DelayReason = DelayBelowNetSavings
	}
	return res
}

// selectNetBenefit evaluates every suffix starting position k over the sorted
// candidate list. Once k is folded, all later modifications sit behind the same
// cache-prefix break, so the rebuild cost is paid once (from items[k].start) no
// matter how many later blocks are folded. Packing into chunks uses prefix
// sums + binary search, making the whole scan O(n log n * MaxChunksPerEvent)
// instead of exponential enumeration.
func selectNetBenefit(items []selectionItem, bodyLen int, session *Session, budget Budget, profile *rebuildProfile) selectionResult {
	res := newSelectionResult(SelectionStrategyNetBenefit, RebuildSourceNone)
	n := len(items)
	if n == 0 {
		res.Rejected = true
		return res
	}
	prefixBytes := make([]int, n+1)
	prefixNet := make([]int, n+1)
	prefixTokens := make([]int, n+1)
	for i, item := range items {
		prefixBytes[i+1] = prefixBytes[i] + item.width
		prefixNet[i+1] = prefixNet[i] + item.net
		prefixTokens[i+1] = prefixTokens[i] + item.tokens
	}
	chunkEnd := func(pos int) int {
		if budget.MaxNewBytes <= 0 || pos >= n {
			return n
		}
		lo, hi := pos+1, n
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if prefixBytes[mid]-prefixBytes[pos] <= budget.MaxNewBytes {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo
	}

	haveBest := false
	bestScore, bestNet, bestBytes, bestTokens := 0, 0, 0, 0
	bestK, bestEnd := 0, 0
	bestSource := ""
	bestEarliest, bestRebuild := -1, -1
	missingSource := ""
	nonTextEnd := -1
	belowNet := false
	knownSource := RebuildSourcePositionUsage
	if profile != nil && len(profile.blocks)+len(profile.sticky) > 0 {
		knownSource = RebuildSourceBlockDistribution
	}
	for k := 0; k < n; k++ {
		res.Evaluations++
		end := k
		for chunks := 0; chunks < MaxChunksPerEvent && end < n; chunks++ {
			end = chunkEnd(end)
		}
		sumBytes := prefixBytes[end] - prefixBytes[k]
		if budget.MinNewBytes > 0 && sumBytes < budget.MinNewBytes {
			res.Rejections.BelowMinBytes++
			continue
		}
		sumNet := prefixNet[end] - prefixNet[k]
		if budget.MinNetTokens > 0 && sumNet < budget.MinNetTokens {
			belowNet = true
			res.Rejections.BelowMinNet++
			continue
		}
		earliest := items[k].start
		rebuild, _, source, ok := estimateRebuildTokensWithProfile(bodyLen, earliest, sumNet, session, profile)
		if profile != nil && profile.shadowWork != nil && profile.shadowWork.reason != "" {
			return res
		}
		if !ok {
			res.Rejections.noteUnknown(source)
			if source == RebuildSourceNonTextUnknown {
				if nonTextEnd < 0 {
					if profile.shadowShape != nil {
						nonTextEnd = profile.shadowShape.nonTextEnd
					} else {
						nonTextEnd = 0
						for _, block := range profile.blocks {
							if block.NonText {
								nonTextEnd = max(nonTextEnd, block.Span.End)
							}
						}
					}
				}
				if nonTextEnd <= earliest {
					res.Rejections.NonTextOnlyPrefix++
				} else {
					res.Rejections.NonTextSuffixOrBoth++
				}
			}
			if missingSource == "" && source != "" {
				missingSource = source
			}
			continue
		}
		if source != "" {
			knownSource = source
			res.RebuildSource = source
		}
		score := budget.score(sumNet, rebuild)
		if score <= 0 {
			res.Rejections.NonPositiveBenefit++
		}
		if assignCombination(true, !haveBest, score, sumNet, sumBytes, earliest, k, end,
			bestScore, bestNet, bestBytes, bestEarliest, bestK, bestEnd) {
			haveBest = true
			bestScore, bestNet, bestBytes = score, sumNet, sumBytes
			bestTokens = prefixTokens[end] - prefixTokens[k]
			bestK, bestEnd = k, end
			bestSource = source
			bestEarliest, bestRebuild = earliest, rebuild
		}
	}
	if !haveBest {
		res.Rejected = true
		if missingSource != "" && !belowNet {
			res.RebuildSource = missingSource
			res.DelayReason = DelayRebuildMissing
		} else if belowNet {
			res.RebuildSource = knownSource
			res.DelayReason = DelayBelowNetSavings
		} else if missingSource != "" {
			res.RebuildSource = missingSource
			res.DelayReason = DelayRebuildMissing
		}
		return res
	}
	res.NetTokens = bestNet
	res.Bytes = bestBytes
	res.Tokens = bestTokens
	res.Earliest = bestEarliest
	res.RebuildTokens = bestRebuild
	res.RebuildSource = bestSource
	if res.RebuildSource == "" || res.RebuildSource == RebuildSourceNone {
		res.RebuildSource = knownSource
	}
	res.RebuildEarliest = bestEarliest
	res.NetBenefit = wholeBenefit(bestScore)
	if bestScore <= 0 {
		res.Rejected = true
		return res
	}
	res.Picked = make([]int, 0, bestEnd-bestK)
	for i := bestK; i < bestEnd; i++ {
		res.Picked = append(res.Picked, items[i].index)
	}
	return res
}

// assignCombination applies the deterministic tie-break: higher net benefit,
// then higher gross net saving, then more bytes folded, then the earlier start
// offset, then the earlier suffix index. exact is true for the first candidate.
func assignCombination(_ bool, exact bool, score, sumNet, sumBytes, earliest, k, end,
	bestScore, bestNet, bestBytes, bestEarliest, bestK, bestEnd int) bool {
	if exact {
		return true
	}
	if score != bestScore {
		return score > bestScore
	}
	if sumNet != bestNet {
		return sumNet > bestNet
	}
	if sumBytes != bestBytes {
		return sumBytes > bestBytes
	}
	if earliest != bestEarliest {
		return earliest < bestEarliest
	}
	if k != bestK {
		return k < bestK
	}
	return end < bestEnd
}
