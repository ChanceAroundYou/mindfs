package proxy

import "mindfs/server/internal/agent/fold"

func (r foldResult) firstForwardBlocks() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.NewBlocks
}

func (r foldResult) firstForwardReused() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.ReusedBlocks
}

func metadataAttributedRebuild(changed bool, usage fold.Usage, writePresent bool) (int, string) {
	if usage.Source != fold.UsageSourceResponse {
		return -1, "usage_missing"
	}
	if !changed {
		return 0, "not_rewritten"
	}
	if usage.CacheWrite > 0 || (writePresent && usage.CacheWrite == 0) {
		return usage.CacheWrite, "cache_creation"
	}
	// Normalized usage does not distinguish an explicitly reported zero
	// cache-write count from a missing counter. Do not infer a zero cost.
	return -1, "missing_fields"
}

// Preserve only the origin class and field presence. The normalized Usage
// counters alone cannot distinguish a missing field from an explicit zero.
func (r *liveCompactMetadataRequest) recordEvidence(t usageTotals, source, base string) {
	if r == nil || source != fold.UsageSourceResponse {
		return
	}
	if r.base.Projection != nil {
		r.base.Projection.OutputPresent = t.seenOutput
	}
	r.base.UsageProvenance = usageProvenance(source, base)
	if t.Seen && t.fieldsObserved && t.seenContext {
		r.base.CacheReadPresent = t.seenRead
		r.base.CacheWritePresent = t.seenWrite
	}
}
