package proxy

import (
	"slices"

	"mindfs/server/internal/agent/fold"
)

func knownOutcome(v string, values ...string) string {
	if slices.Contains(values, v) {
		return v
	}
	return "unknown"
}

// terminalClass maps the proxy's finite stream_outcome enum onto the three
// report buckets. Missing or unrecognized values stay unknown: legacy files,
// unobserved and encoded responses are never backfilled into a terminal
// detail after the fact.
func terminalClass(r *liveCompactMetadataRecord) string {
	switch r.StreamOutcome {
	case "complete", "complete_read_canceled":
		return "usage"
	case "write_error", "upstream_failed", "canceled", "read_error":
		return "failed"
	default:
		return "unknown"
	}
}

// addOutcome records request-level classifications independently from usage
// completeness and rejection statistics, so a missing usage cannot mask a
// history problem. The first-response gateway class and the recovery outcome
// stay separate from the final stream state.
func (a *InputAccount) addOutcome(r *liveCompactMetadataRecord) {
	if r.HTTPStatus == 200 {
		a.HTTP200++
		a.StreamDetails[knownOutcome(r.StreamOutcome, "complete", "complete_read_canceled", "write_error", "oversize", "malformed", "upstream_failed", "canceled", "read_error", "missing_terminal", "missing_usage", "invalid_usage", "encoded", "unobserved")]++
		a.Terminal[terminalClass(r)]++
	}
	if r.GatewayClass != "" {
		a.Gateway[knownOutcome(r.GatewayClass, "uninspectable", "unmatched", "wrapped_invalid_encrypted")]++
	}
	if r.Recovery != "" {
		a.Recovery[knownOutcome(r.Recovery, "replaced", "replaced_twice", "retry_failed", "replaced_retry_failed")]++
	}
	if r.Projection != nil && r.Projection.HistoryDetail != "" {
		a.History[knownOutcome(r.Projection.HistoryDetail, "unsupported", "no_baseline", "ambiguous", "system_changed", "tools_changed", "parameters_changed", "shorter", "prefix_changed", "opaque_tail", "identical", "append", "representation_changed", "format_only")]++
	}
}

// addCapacityExtra keeps the extra group exclusive from the strict forecast
// and out of cache heat and cost attribution. A candidate is a record whose
// strict pairing failed only on a history change that the shadow probe
// matched as a whitespace-only format difference. Every other pairing check
// still applies, and a replaced body is rejected: its usage never describes
// the request actually forwarded. Adjacent and cross-gap samples are listed
// separately under the same forecastExclusion limits.
func addCapacityExtra(a *InputAccount, idx sampleIndex, r *liveCompactMetadataRecord, pair, action string) {
	p := r.Projection
	if p == nil || p.Reason != "history_changed" || p.CapacityMatch != "whitespace" {
		return
	}
	if pair != "history_changed" {
		a.ExtraExcluded[pair]++
		return
	}
	if r.UsageProvenance != fold.UsageProvenanceRelay && r.UsageProvenance != fold.UsageProvenanceUpstream {
		a.ExtraExcluded["unknown_provenance"]++
		return
	}
	if reason := idx.baselineMismatch(r); reason != "" {
		a.ExtraExcluded[reason]++
		return
	}
	if reason := forecastExclusion(r, "", action); reason != "" {
		a.ExtraExcluded[reason]++
		return
	}
	path := action + "_adjacent"
	if r.SampleSequence-r.Projection.BaseSequence > 1 {
		path = action + "_gap"
	}
	if a.ExtraByPath[path] == nil {
		a.ExtraByPath[path] = &ForecastGroup{}
	}
	a.ExtraForecast.add(r)
	a.ExtraByPath[path].add(r)
}
