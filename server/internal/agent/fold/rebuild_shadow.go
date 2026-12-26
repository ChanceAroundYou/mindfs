package fold

import "sort"

const RebuildSourceNonTextWindowCeiling = "nontext_window_ceiling"

// nonTextRebuildBound charges the entire effective context window for the
// reusable input prefix that a rewrite could invalidate. A valid input prefix
// cannot exceed that capacity, even when the current cache grew since the last
// usage sample. This is conditional on the window being the actual model
// limit; it does not bound billing or unrelated changes in usage.
type nonTextRebuildBound struct {
	ceiling int
	bodyLen int
	spans   []Span
}

func prepareNonTextRebuildBound(bodyLen int, window WindowResolution, session *Session, profile *rebuildProfile) *nonTextRebuildBound {
	switch window.Source {
	case WindowSourceObserved, WindowSourceContext, WindowSourceAdapter:
		// No estimate from a planning-only configuration or harness fallback.
	default:
		return nil
	}
	if window.Tokens <= 0 || profile == nil || profile.unreliable != "" || bodyLen <= 0 || len(profile.body) != bodyLen ||
		!cacheDataReliable(session) || session.CacheState != CacheHot ||
		session.LastContext > window.Tokens || session.LastCacheRead <= 0 || session.LastCacheRead > session.LastContext ||
		session.LastCacheCreation < 0 || session.LastCacheCreation > session.LastContext-session.LastCacheRead {
		return nil
	}
	var nonText bool
	for _, block := range profile.blocks {
		nonText = nonText || block.NonText
		if !validProfileSpan(block.Span, bodyLen) {
			return nil
		}
	}
	if !nonText {
		return nil
	}
	spans := make([]Span, 0, len(profile.blocks)+len(profile.sticky))
	for _, sticky := range profile.sticky {
		if !validProfileSpan(sticky.span, bodyLen) || sticky.tokens < 0 {
			return nil
		}
		spans = append(spans, sticky.span)
	}
	for _, block := range profile.blocks {
		if !shadowBlockAdmitted(block.Span, profile.sticky, &spans) {
			return nil
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
	for i := 1; i < len(spans); i++ {
		if spans[i-1].End > spans[i].Start {
			return nil
		}
	}
	return &nonTextRebuildBound{
		ceiling: window.Tokens,
		bodyLen: bodyLen, spans: spans,
	}
}

func shadowBlockAdmitted(span Span, sticky []rebuildSticky, spans *[]Span) bool {
	inside := false
	for _, s := range sticky {
		if containsSpan(s.span, span) {
			inside = true
		} else if spansOverlap(s.span, span) {
			return false
		}
	}
	if !inside {
		*spans = append(*spans, span)
	}
	return true
}

func (b *nonTextRebuildBound) estimate(earliest int) (int, bool) {
	if earliest < 0 || earliest > b.bodyLen {
		return 0, false
	}
	i := sort.Search(len(b.spans), func(i int) bool { return b.spans[i].End > earliest })
	if i < len(b.spans) && b.spans[i].Start < earliest {
		return 0, false
	}
	return b.ceiling, true
}
