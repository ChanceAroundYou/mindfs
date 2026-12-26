package proxy

import "mindfs/server/internal/agent/fold"

// FoldFollowups describes adjacent requests from a single node and harness.
// Uncached deltas include prompt growth and relay effects. Neither the deltas
// nor cache creation are a counterfactual cost of folding.
type FoldFollowups struct {
	// When writes cost the same as fresh input, the full non-read input
	// delta suffices. Do not infer a zero write count for these batches.
	FlatPriceSaved       int64           `json:"estimated_saved_without_write_premium"`
	FlatPriceExcess      int64           `json:"excess_uncached_without_write_premium"`
	Sensitivity          FoldSensitivity `json:"sensitivity_inputs"`
	NewBatches           int             `json:"new_batches"`
	Unlinked             int             `json:"unlinked"`
	MissingWrite         int             `json:"missing_write"`
	CacheWriteTokens     int64           `json:"reported_cache_write_tokens"`
	WireSavedBytes       int64           `json:"wire_saved_bytes"`
	WithBaseline         int             `json:"with_baseline"`
	UncachedDelta        int64           `json:"uncached_delta_vs_previous"`
	WithNext             int             `json:"with_next"`
	NextUncachedDelta    int64           `json:"next_uncached_delta_vs_previous"`
	StickyFollowups      int             `json:"sticky_followups"`
	EstimatedReuseTokens int64           `json:"estimated_reuse_tokens"`
}

type followupKey struct {
	process                int64
	generation             uint64
	epoch                  int
	harness, route, bucket string
	seq                    uint64
}

func followupIdentity(r *liveCompactMetadataRecord) followupKey {
	return followupKey{r.ProcessEpoch, r.Generation, r.CompactionEpoch, r.Harness, r.Route, r.SessionBucket, r.SampleSequence}
}

// Require both a usable response and evidence that this was the authoritative
// sample. In-flight overlap, missing fields and non-2xx responses break a run.
func usableFollowup(r *liveCompactMetadataRecord) bool {
	if r == nil || !r.Completed || r.HTTPStatus < 200 || r.HTTPStatus >= 300 ||
		r.CacheStateAfter == "" || r.CacheStateAfter == fold.CacheUnobserved || !r.CacheReadPresent ||
		r.Usage.Source != fold.UsageSourceResponse || r.ActualContextTokens <= 0 {
		return false
	}
	u := r.Usage
	return u.ContextTokens == r.ActualContextTokens && u.CacheRead >= 0 && u.CacheRead <= u.ContextTokens &&
		u.RewriteTokens == u.ContextTokens-u.CacheRead && u.CacheWrite >= 0 && u.CacheWrite <= u.RewriteTokens
}

// RequestSequence is node-wide, while SampleSequence is local to a session.
// Index by the latter so out-of-order completion and unrelated traffic don't
// masquerade as gaps. A duplicate makes the sample unusable in either direction.
func replayFoldFollowups(rows []liveCompactMetadataRecord) map[string]FoldFollowups {
	index := make(map[followupKey]*liveCompactMetadataRecord, len(rows))
	for i := range rows {
		r := &rows[i]
		if r.ProcessEpoch <= 0 || r.Generation == 0 || r.SampleSequence == 0 || r.Harness == "" || r.Route == "" {
			continue
		}
		k := followupIdentity(r)
		if _, dup := index[k]; dup {
			index[k] = nil
		} else {
			index[k] = r
		}
	}
	out := make(map[string]FoldFollowups)
	for i := range rows {
		r := &rows[i]
		if !r.Folds.Changed || !r.Folds.FoldApplied || r.Folds.NewBlocks <= 0 {
			continue
		}
		s := out[r.Harness]
		s.NewBatches++
		k := followupIdentity(r)
		if index[k] != r || !usableFollowup(r) {
			s.Unlinked++
			out[r.Harness] = s
			continue
		}
		s.WireSavedBytes += int64(r.Folds.WireSavedBytes)
		if r.CacheWritePresent {
			s.CacheWriteTokens += int64(r.Usage.CacheWrite)
		} else {
			s.MissingWrite++
		}
		k.seq--
		prev := index[k]
		if usableFollowup(prev) && prev.UsageProvenance == r.UsageProvenance && prev.Folds.NewBlocks == 0 &&
			prev.Folds.FirstForwardNew == 0 && r.Folds.FirstForwardNew == 0 && r.Cost.NewNetTokens > 0 {
			s.WithBaseline++
			excess := int64(max(0, r.Usage.RewriteTokens-prev.Usage.RewriteTokens))
			s.FlatPriceSaved += int64(r.Cost.NewNetTokens)
			s.FlatPriceExcess += excess
			comparable := prev.CacheWritePresent && r.CacheWritePresent
			if comparable {
				s.Sensitivity.Batches++
				s.Sensitivity.EstimatedSaved += int64(r.Cost.NewNetTokens)
				s.Sensitivity.ExcessUncached += excess
				s.Sensitivity.ExcessWrites += int64(max(0, r.Usage.CacheWrite-prev.Usage.CacheWrite))
			}
			s.UncachedDelta += int64(r.Usage.RewriteTokens - prev.Usage.RewriteTokens)
			// Sticky totals have no per-block identity. Require the same block
			// count and net estimate, and stop at the next rewrite or discontinuity.
			for k.seq = r.SampleSequence + 1; k.seq != 0; k.seq++ {
				next := index[k]
				if !usableFollowup(next) || next.UsageProvenance != r.UsageProvenance || !next.Folds.Changed || !next.Folds.FoldApplied ||
					next.Folds.NewBlocks != 0 || next.Folds.FirstForwardNew != 0 ||
					next.Folds.StickyBlocks != r.Folds.StickyBlocks+r.Folds.NewBlocks ||
					next.Cost.StickyNetTokens != r.Cost.StickyNetTokens+r.Cost.NewNetTokens {
					break
				}
				if k.seq == r.SampleSequence+1 {
					s.WithNext++
					s.NextUncachedDelta += int64(next.Usage.RewriteTokens - prev.Usage.RewriteTokens)
				}
				s.StickyFollowups++
				s.FlatPriceSaved += int64(r.Cost.NewNetTokens)
				if comparable {
					s.Sensitivity.EstimatedSaved += int64(r.Cost.NewNetTokens)
				}
				s.EstimatedReuseTokens += int64(r.Cost.NewNetTokens)
			}
		}
		out[r.Harness] = s
	}
	return out
}

// FoldSensitivity uses only adjacent samples with explicit read and write
// counters. Assume the removed tokens would have been cache hits, charge
// any increase in uncached input at the fold, and add any write premium.
// No credit for unrelated decreases. This is a scenario, not a bill.
type FoldSensitivity struct {
	Batches        int   `json:"batches"`
	EstimatedSaved int64 `json:"estimated_saved"`
	ExcessUncached int64 `json:"excess_uncached"`
	ExcessWrites   int64 `json:"excess_writes"`
}

// NetEquivalent returns uncached-input equivalents at caller-supplied price ratios.
func (s FoldSensitivity) NetEquivalent(readRatio, writeRatio float64) float64 {
	return float64(s.EstimatedSaved)*readRatio - float64(s.ExcessUncached)*(1-readRatio) - float64(s.ExcessWrites)*(writeRatio-1)
}

// PriceScenario returns the estimated net input equivalents and the number
// of batches that supplied all counters needed by the requested price ratio.
func (s FoldFollowups) PriceScenario(readRatio, writeRatio float64) (float64, int) {
	if writeRatio == 1 {
		return float64(s.FlatPriceSaved)*readRatio - float64(s.FlatPriceExcess)*(1-readRatio), s.WithBaseline
	}
	return s.Sensitivity.NetEquivalent(readRatio, writeRatio), s.Sensitivity.Batches
}
