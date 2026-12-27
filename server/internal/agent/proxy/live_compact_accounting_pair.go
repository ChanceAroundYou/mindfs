package proxy

import "mindfs/server/internal/agent/fold"

type issueKey struct {
	process int64
	request uint64
}
type sampleIndex struct {
	samples map[followupKey]*liveCompactMetadataRecord
	issued  map[issueKey]int
}

func identified(r *liveCompactMetadataRecord) bool {
	return r.SessionBucket != "" && r.ProcessEpoch > 0 && r.Generation > 0 && r.SampleSequence > 0 && r.Harness != "" && r.Route != ""
}

// RequestSequence is node-wide, while SampleSequence is local to a session.
// Duplicated identities are ambiguous in both directions.
func indexSamples(rows []liveCompactMetadataRecord) sampleIndex {
	idx := sampleIndex{make(map[followupKey]*liveCompactMetadataRecord, len(rows)), make(map[issueKey]int)}
	for i := range rows {
		r := &rows[i]
		if r.ProcessEpoch > 0 && r.RequestSequence > 0 {
			idx.issued[issueKey{r.ProcessEpoch, r.RequestSequence}]++
		}
		if !identified(r) {
			continue
		}
		k := followupIdentity(r)
		if _, dup := idx.samples[k]; dup {
			idx.samples[k] = nil
		} else {
			idx.samples[k] = r
		}
	}
	return idx
}

func (idx sampleIndex) duplicate(r *liveCompactMetadataRecord) bool {
	return idx.issued[issueKey{r.ProcessEpoch, r.RequestSequence}] > 1 || identified(r) && idx.samples[followupIdentity(r)] != r
}

func (idx sampleIndex) previous(r *liveCompactMetadataRecord) *liveCompactMetadataRecord {
	k := followupIdentity(r)
	k.seq--
	return idx.samples[k]
}

func (idx sampleIndex) linked(r, previous *liveCompactMetadataRecord) bool {
	if previous == nil || previous.Recovery != "" || r.Recovery != "" || idx.duplicate(previous) || idx.duplicate(r) || r.WindowTokens != previous.WindowTokens {
		return false
	}
	if r.Projection == nil {
		return previous.Projection == nil
	}
	return r.Projection.BaseSequence == previous.SampleSequence && idx.pairing(r) == ""
}

func trustedContext(r *liveCompactMetadataRecord) bool {
	// A cache breakdown is optional when the protocol reports total input.
	// Reject contradictory counters even if the producer marked them accepted.
	if r.CacheReadPresent {
		return incompleteInput(r) == ""
	}
	return successfulRequest(r) && r.Usage.Source == fold.UsageSourceResponse &&
		r.ActualContextTokens > 0 && r.ActualContextTokens == r.Usage.ContextTokens &&
		(r.Route == liveCompactRouteResponses || r.Route == liveCompactRouteChat)
}

// A request-time baseline may predate a missing sample, but cannot be
// substituted after the fact. Only the named, already accepted request counts.
func (idx sampleIndex) pairing(r *liveCompactMetadataRecord) string {
	p := r.Projection
	switch {
	case p == nil:
		return "legacy"
	case !identified(r) || r.RequestSequence == 0 || p.Completion == 0 || p.RouteBucket == 0:
		return "unknown_identity"
	case idx.duplicate(r):
		return "duplicate"
	case p.Acceptance == "":
		return "unknown_acceptance"
	case p.Acceptance != "accepted":
		return "response_" + p.Acceptance
	case !trustedContext(r):
		return "unknown_context"
	case p.Reason == "":
		return "unknown_prefix"
	case p.Reason != "ok":
		return p.Reason
	}
	return idx.baselineMismatch(r)
}

// Baseline checks shared by the strict pairing and the shadow capacity
// group: request-time frozen baseline, unique identity, generation, window,
// route bucket, provenance and completion order.
func (idx sampleIndex) baselineMismatch(r *liveCompactMetadataRecord) string {
	p := r.Projection
	if p.BaseSequence == 0 || p.BaseSequence >= r.SampleSequence {
		return "invalid_baseline"
	}
	if r.Recovery != "" {
		return "recovery_replaced"
	}
	k := followupIdentity(r)
	k.seq = p.BaseSequence
	base := idx.samples[k]
	if base == nil || base.Projection == nil || idx.duplicate(base) {
		return "baseline_unavailable"
	}
	b := base.Projection
	if base.Recovery != "" || !trustedContext(base) || b.Acceptance != "accepted" || b.RouteBucket != p.RouteBucket ||
		base.WindowTokens != r.WindowTokens || base.UsageProvenance != r.UsageProvenance ||
		base.RequestSequence == 0 || base.RequestSequence >= r.RequestSequence ||
		b.Completion == 0 || b.Completion >= p.Completion {
		return "baseline_mismatch"
	}
	return ""
}
