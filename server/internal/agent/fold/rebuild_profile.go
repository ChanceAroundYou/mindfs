package fold

// Rebuild estimation from message-block distribution.
//
// The legacy estimator scales the earliest modified byte offset linearly over
// the whole body. That treats a base64 image or other non-text payload as if
// its bytes had the same token density as prose. The profile path partitions
// the body into content blocks plus structural gaps, replaces committed
// sticky blocks with their encoded pointer weight, and refuses to guess when
// non-text blocks or a boundary inside a content block make the distribution
// unreliable.

const (
	RebuildSourceBlockDistribution       = "block_distribution"
	RebuildSourceNonTextPrefixModelUpper = "nontext_prefix_model_upper"
	RebuildSourceNonTextUnknown          = "nontext_unknown"
	RebuildSourceDistributionUnknown     = "distribution_unknown"
)

type rebuildSticky struct {
	span   Span
	tokens int
}

type rebuildProfile struct {
	matched           []prefixObservation
	opaque            bool
	body              []byte
	blocks            []Block
	sticky            []rebuildSticky
	unreliable        string
	shadowNonText     *nonTextRebuildBound
	shadowPrefixModel bool
	shadowWork        *policyShadowWork
	shadowShape       *policyShadowProfileShape
}

type rebuildInterval struct {
	start, end int
	tokens     int
	content    bool
}

// estimateRebuildTokensWithProfile returns the estimate plus a diagnostic
// source. When the profile cannot support a reliable estimate, ok is false and
// source names the missing value instead of silently reusing linear bytes.
func estimateRebuildTokensWithProfile(bodyLen, earliest, net int, session *Session, profile *rebuildProfile) (int, int, string, bool) {
	if !cacheDataReliable(session) || bodyLen <= 0 {
		return 0, 0, "", false
	}
	if profile == nil || len(profile.blocks) == 0 && len(profile.sticky) == 0 && profile.unreliable == "" {
		rebuild, prefix, ok := estimateRebuildTokens(bodyLen, earliest, session)
		if !ok {
			return 0, 0, "", false
		}
		return rebuild, prefix, RebuildSourcePositionUsage, true
	}
	if profile.unreliable != "" {
		return 0, 0, profile.unreliable, false
	}
	if len(profile.body) != bodyLen {
		return 0, 0, RebuildSourceDistributionUnknown, false
	}
	body := profile.body
	if earliest < 0 {
		earliest = 0
	}
	if earliest > bodyLen {
		earliest = bodyLen
	}
	if cost, prefix, ok := profile.measuredRebuild(earliest, session); ok {
		return cost, prefix, RebuildSourceMeasuredPrefix, true
	}
	if shape := profile.shadowShape; shape != nil {
		switch {
		case shape.invalidBeforeNonText:
			return 0, 0, RebuildSourceDistributionUnknown, false
		case shape.hasNonText:
			if bound := profile.shadowNonText; bound != nil {
				if upper, ok := bound.estimate(earliest); ok {
					return upper, -1, RebuildSourceNonTextWindowCeiling, true
				}
			}
			if !profile.shadowPrefixModel || shape.nonTextEnd > earliest {
				return 0, 0, RebuildSourceNonTextUnknown, false
			}
		}
		// Check the non-text boundary above for each individual cut before
		// using the common distribution, even on a cache hit.
		if shape.totalWeight > 0 {
			return estimateWeightedSuffix(shape.weighted, shape.totalWeight, earliest, net, session, shape.hasNonText)
		}
	}
	if work := profile.shadowWork; work != nil && !work.charge(bodyLen, len(profile.blocks)+len(profile.sticky)) {
		return 0, 0, "", false
	}
	prefixModel := false
	for _, block := range profile.blocks {
		if !validProfileSpan(block.Span, bodyLen) {
			return 0, 0, RebuildSourceDistributionUnknown, false
		}
		if block.NonText {
			if bound := profile.shadowNonText; bound != nil {
				if upper, ok := bound.estimate(earliest); ok {
					return upper, -1, RebuildSourceNonTextWindowCeiling, true
				}
			}
			if !profile.shadowPrefixModel || block.Span.End > earliest {
				return 0, 0, RebuildSourceNonTextUnknown, false
			}
			prefixModel = true
		}
	}
	sticky := make([]rebuildSticky, 0, len(profile.sticky))
	for _, s := range profile.sticky {
		if !validProfileSpan(s.span, bodyLen) || s.tokens < 0 {
			return 0, 0, RebuildSourceDistributionUnknown, false
		}
		sticky = append(sticky, s)
	}
	// Sticky pointers take the place of the original committed block bytes.
	// A partial overlap cannot be split reliably; containment is fine.
	intervals := make([]rebuildInterval, 0, len(profile.blocks)+len(sticky)+4)
	for _, s := range sticky {
		for _, other := range sticky {
			if s.span.Start == other.span.Start && s.span.End == other.span.End {
				continue
			}
			if spansOverlap(s.span, other.span) {
				return 0, 0, RebuildSourceDistributionUnknown, false
			}
		}
		for _, other := range intervals {
			if spansOverlap(s.span, Span{Start: other.start, End: other.end}) {
				return 0, 0, RebuildSourceDistributionUnknown, false
			}
		}
		intervals = append(intervals, rebuildInterval{start: s.span.Start, end: s.span.End, tokens: s.tokens, content: true})
	}
	for _, block := range profile.blocks {
		if block.Span.End <= block.Span.Start {
			continue
		}
		insideSticky := false
		for _, s := range sticky {
			if containsSpan(s.span, block.Span) {
				insideSticky = true
				break
			}
			if spansOverlap(s.span, block.Span) {
				return 0, 0, RebuildSourceDistributionUnknown, false
			}
		}
		if insideSticky {
			continue
		}
		weight := 0
		if !block.NonText {
			weight = EstimateByteTokens(body[block.Span.Start:block.Span.End])
		}
		intervals = append(intervals, rebuildInterval{
			start: block.Span.Start, end: block.Span.End, tokens: weight, content: true,
		})
	}
	// Add structural gaps so the weight covers the whole body and does not
	// silently discard system/tool definitions or JSON framing.
	sortIntervals(intervals)
	covered := 0
	withGaps := make([]rebuildInterval, 0, len(intervals)*2+1)
	for _, iv := range intervals {
		if iv.start < covered {
			return 0, 0, RebuildSourceDistributionUnknown, false
		}
		if iv.start > covered {
			withGaps = append(withGaps, rebuildInterval{
				start: covered, end: iv.start,
				tokens: EstimateByteTokens(body[covered:iv.start]),
			})
		}
		withGaps = append(withGaps, iv)
		covered = iv.end
	}
	if covered < bodyLen {
		withGaps = append(withGaps, rebuildInterval{
			start: covered, end: bodyLen,
			tokens: EstimateByteTokens(body[covered:bodyLen]),
		})
	}
	totalWeight := 0
	for _, iv := range withGaps {
		totalWeight += iv.tokens
	}
	if totalWeight <= 0 {
		return 0, 0, RebuildSourceDistributionUnknown, false
	}
	if shape := profile.shadowShape; shape != nil {
		shape.weighted, shape.totalWeight = withGaps, totalWeight
	}
	return estimateWeightedSuffix(withGaps, totalWeight, earliest, net, session, prefixModel)
}

func estimateWeightedSuffix(withGaps []rebuildInterval, totalWeight, earliest, net int, session *Session, prefixModel bool) (int, int, string, bool) {
	prefixWeight := 0
	for _, iv := range withGaps {
		if iv.end <= earliest {
			prefixWeight += iv.tokens
			continue
		}
		if iv.start < earliest && iv.end > earliest {
			if iv.content {
				return 0, 0, RebuildSourceDistributionUnknown, false
			}
			spanBytes := iv.end - iv.start
			if spanBytes > 0 {
				prefixWeight += (iv.tokens*(earliest-iv.start) + spanBytes/2) / spanBytes
			}
		}
		break
	}
	prefixTokens := (session.LastContext*prefixWeight + totalWeight/2) / totalWeight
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
	if prefixModel {
		// Zero unknown prefix weight minimizes prefix/total given fixed
		// historical usage and non-negative unknown weights. Do not subtract
		// the shrink adjustment: it also falls as total weight increases.
		return rebuild, prefixTokens, RebuildSourceNonTextPrefixModelUpper, true
	}
	// The old cached suffix includes text about to be archived. Charge
	// no more than the entire surviving suffix. This still charges the
	// full cache loss when all savings could have come from fresh input.
	// Scale down overestimates using the same sticky-adjusted distribution
	// as the prefix, but never inflate the predicted saving.
	shrink := max(net, 0) * session.LastContext / max(totalWeight, session.LastContext)
	rebuild = min(rebuild, max(0, session.LastContext-prefixTokens-shrink))
	return rebuild, prefixTokens, RebuildSourceBlockDistribution, true
}

func validProfileSpan(sp Span, bodyLen int) bool {
	return sp.Start >= 0 && sp.End <= bodyLen && sp.End >= sp.Start
}

func spansOverlap(a, b Span) bool {
	if a.Start == a.End || b.Start == b.End {
		return false
	}
	return a.Start < b.End && b.Start < a.End
}

func containsSpan(outer, inner Span) bool {
	return outer.Start <= inner.Start && outer.End >= inner.End
}

func sortIntervals(intervals []rebuildInterval) {
	for i := 1; i < len(intervals); i++ {
		for j := i; j > 0 && intervals[j].start < intervals[j-1].start; j-- {
			intervals[j], intervals[j-1] = intervals[j-1], intervals[j]
		}
	}
}

// Recheck the actual batch. A failed archive can leave a much longer
// surviving suffix than the selection predicted, even above the net floor.
func renderedBatchProfitable(budget Budget, out *Outcome, replacements []Replacement, net, bodyLen int, session *Session, profile *rebuildProfile) bool {
	if out.SelectionStrategy != SelectionStrategyNetBenefit || len(replacements) == 0 {
		return true
	}
	earliest := replacements[0].Span.Start
	for _, r := range replacements[1:] {
		earliest = min(earliest, r.Span.Start)
	}
	rebuild, _, source, ok := estimateRebuildTokensWithProfile(bodyLen, earliest, net, session, profile)
	if !ok {
		return false
	}
	out.EstimatedRebuildTokens = rebuild
	out.EstimatedRebuildSource = source
	out.EstimatedRebuildEarliest = earliest
	score := budget.score(net, rebuild)
	out.EstimatedNetBenefitTokens = wholeBenefit(score)
	return score > 0
}
