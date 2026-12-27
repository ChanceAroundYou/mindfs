package proxy

import (
	"sort"

	"mindfs/server/internal/agent/fold"
)

// InputAccount covers one node file, host, wire protocol, route and window.
// All token counters are for successful requests with complete I and H,
// except output (independent evidence). Neither reads of archived content nor
// estimated rebuilds are surcharges on top of measured input.
type InputAccount struct {
	Harness            string                    `json:"harness"`
	Route              string                    `json:"route"`
	Window             int                       `json:"window_tokens"`
	RouteBucket        uint64                    `json:"route_bucket,omitempty"`
	FirstTS            int64                     `json:"first_ts"`
	LastTS             int64                     `json:"last_ts"`
	Records            int                       `json:"records"`
	Failed             int                       `json:"failed_requests"`
	ArchiveFailures    int                       `json:"archive_failures"`
	Complete           int                       `json:"complete_input_samples"`
	Missing            map[string]int            `json:"input_unavailable"`
	TotalInput         int64                     `json:"total_input"`
	CacheRead          int64                     `json:"cache_read"`
	CacheWrite         int64                     `json:"reported_cache_write"`
	MissingWrite       int                       `json:"missing_write_samples"`
	UnknownWriteTokens int64                     `json:"unclassified_write_upper_bound"`
	Output             int64                     `json:"output_tokens"`
	OutputSamples      int                       `json:"output_samples"`
	EstimatedFresh     int64                     `json:"estimated_fresh"`
	EstimatedRebuild   int64                     `json:"estimated_rebuild"`
	Unattributed       int64                     `json:"unattributed"`
	ByAction           map[string]*ActionUsage   `json:"by_action"`
	ReadBacks          ReadBackDelta             `json:"read_back_deltas"`
	Excluded           map[string]int            `json:"forecast_excluded"`
	HTTP200            int                       `json:"http_200_requests"`
	StreamDetails      map[string]int            `json:"stream_outcomes"`
	Terminal           map[string]int            `json:"terminal_classification"`
	Gateway            map[string]int            `json:"gateway_class"`
	Recovery           map[string]int            `json:"recovery"`
	History            map[string]int            `json:"history_detail"`
	ExtraExcluded      map[string]int            `json:"capacity_forecast_excluded"`
	ExtraForecast      ForecastGroup             `json:"capacity_forecast"`
	ExtraByPath        map[string]*ForecastGroup `json:"capacity_forecast_by_path"`
	Forecast           ForecastGroup             `json:"same_input_forecast"`
	ByPath             map[string]*ForecastGroup `json:"forecast_by_path"`
	EligibleSessions   int                       `json:"eligible_sessions"`
	BySession          []ForecastGroup           `json:"forecast_by_anonymous_session"`
	MaxSessionShare    float64                   `json:"largest_session_share"`
	Holdout            ForecastGroup             `json:"session_holdout"`
}

type ActionUsage struct {
	Records          int   `json:"records"`
	Complete         int   `json:"complete_input_samples"`
	TotalInput       int64 `json:"total_input"`
	CacheRead        int64 `json:"cache_read"`
	WireSavedBytes   int64 `json:"wire_saved_bytes"`
	EstimatedFresh   int64 `json:"estimated_fresh"`
	EstimatedRebuild int64 `json:"estimated_rebuild"`
	Unattributed     int64 `json:"unattributed"`
}

// InputPriceRange is sensitivity in ordinary input token equivalents, for
// complete samples only. Unknown writes may span the entire unclassified miss.
type InputPriceRange struct {
	Samples int     `json:"complete_input_samples"`
	Low     float64 `json:"low"`
	High    float64 `json:"high"`
}

func (a *InputAccount) Price(read, write float64) InputPriceRange {
	base := float64(a.TotalInput-a.CacheRead) + float64(a.CacheRead)*read + float64(a.CacheWrite)*(write-1)
	return InputPriceRange{a.Complete, base, base + float64(a.UnknownWriteTokens)*(write-1)}
}

func accountingAction(f metadataFolds) string {
	switch {
	case f.FirstForwardNew > 0 && f.NewBlocks > 0:
		return "mixed_new"
	case f.FirstForwardNew > 0:
		return "new_first_forward"
	case f.NewBlocks > 0:
		return "new_history"
	case f.Changed && (f.StickyBlocks > 0 || f.FirstForwardReused > 0):
		return "reuse"
	case f.Changed || f.FirstForwardReused > 0 || f.StickyBlocks > 0 || f.FoldApplied:
		return "unknown_change"
	default:
		return "original"
	}
}

func successfulRequest(r *liveCompactMetadataRecord) bool {
	return r.Completed && !r.Interrupted && r.HTTPStatus >= 200 && r.HTTPStatus < 300
}

// Usage.ContextTokens already includes reads in Responses/Chat, and is the
// sum of the three disjoint Messages counters. A partial sum isn't I.
func incompleteInput(r *liveCompactMetadataRecord) string {
	u := r.Usage
	switch {
	case !successfulRequest(r):
		return "request_failed"
	case r.Projection != nil && r.Projection.Acceptance == "invalid_usage":
		return "invalid_usage"
	case u.Source != fold.UsageSourceResponse || u.ContextTokens <= 0 || u.ContextTokens != r.ActualContextTokens:
		return "unknown_input"
	case !r.CacheReadPresent:
		return "missing_read"
	case r.Route == liveCompactRouteMessages && !r.CacheWritePresent:
		return "missing_write"
	case r.Route != liveCompactRouteMessages && r.Route != liveCompactRouteResponses && r.Route != liveCompactRouteChat:
		return "unknown_protocol"
	case u.CacheRead < 0 || u.CacheRead > u.ContextTokens || u.CacheWrite < 0 || u.CacheWrite > u.ContextTokens-u.CacheRead ||
		(!r.CacheWritePresent && u.CacheWrite != 0) || u.RewriteTokens != u.ContextTokens-u.CacheRead:
		return "invalid_usage"
	}
	return ""
}

func (a *InputAccount) addUsage(r *liveCompactMetadataRecord, action, pairing string, duplicate bool) {
	a.Records++
	a.FirstTS = min(a.FirstTS, r.TS)
	a.LastTS = max(a.LastTS, r.TS)
	group := a.ByAction[action]
	if group == nil {
		group = &ActionUsage{}
		a.ByAction[action] = group
	}
	group.Records++
	if duplicate {
		a.Missing["duplicate"]++
		return
	}
	if !successfulRequest(r) {
		a.Failed++
	}
	a.ArchiveFailures += r.Folds.ArchiveFailures
	group.WireSavedBytes += int64(r.Folds.WireSavedBytes)
	u, p := r.Usage, r.Projection
	if p != nil && p.OutputPresent && u.Output >= 0 && u.Source == fold.UsageSourceResponse {
		a.Output += int64(u.Output)
		a.OutputSamples++
	}
	if why := incompleteInput(r); why != "" {
		a.Missing[why]++
		return
	}
	a.Complete++
	a.TotalInput += int64(u.ContextTokens)
	a.CacheRead += int64(u.CacheRead)
	miss := u.ContextTokens - u.CacheRead
	if r.CacheWritePresent {
		a.CacheWrite += int64(u.CacheWrite)
	} else {
		a.MissingWrite++
		a.UnknownWriteTokens += int64(miss)
	}
	fresh, rebuild := 0, 0
	if pairing == "" && p.FreshEstimate >= 0 {
		fresh = min(miss, p.FreshEstimate)
		// An observed write is not evidence of a fold. Limit attribution to
		// verified changes to history with a measured scope and fresh estimate.
		if r.Folds.Changed && r.Folds.FoldApplied && r.Folds.NewBlocks > 0 && p.RebuildLimit >= 0 {
			rebuild = min(miss-fresh, p.RebuildLimit)
		}
	}
	residual := miss - fresh - rebuild
	a.EstimatedFresh += int64(fresh)
	a.EstimatedRebuild += int64(rebuild)
	a.Unattributed += int64(residual)
	group.Complete++
	group.TotalInput += int64(u.ContextTokens)
	group.CacheRead += int64(u.CacheRead)
	group.EstimatedFresh += int64(fresh)
	group.EstimatedRebuild += int64(rebuild)
	group.Unattributed += int64(residual)
}

type ReadBackDelta struct {
	Unknown   int   `json:"unknown_intervals"`
	Intervals int   `json:"measured_intervals"`
	Reads     int   `json:"interface_reads"`
	ToolReads int   `json:"tool_reads"`
	Unique    int   `json:"unique_reads"`
	Failures  int   `json:"failures"`
	Bytes     int64 `json:"bytes"`
}

// First snapshots can already include months of reads. Count only bounded
// differences between request-time snapshots, never the initial balance.
func (d *ReadBackDelta) add(prev, current *liveCompactMetadataRecord) {
	if prev == nil || current.RequestSequence <= prev.RequestSequence || current.Projection == nil || prev.Projection == nil {
		d.Unknown++
		return
	}
	a, b := prev.ReadBacks, current.ReadBacks
	if a.Reads < 0 || a.ToolReads < 0 || a.UniqueReads < 0 || a.Failures < 0 || a.Bytes < 0 ||
		b.Reads < a.Reads || b.ToolReads < a.ToolReads || b.UniqueReads < a.UniqueReads || b.Failures < a.Failures || b.Bytes < a.Bytes {
		d.Unknown++
		return
	}
	d.Intervals++
	d.Reads += b.Reads - a.Reads
	d.ToolReads += b.ToolReads - a.ToolReads
	d.Unique += b.UniqueReads - a.UniqueReads
	d.Failures += b.Failures - a.Failures
	d.Bytes += b.Bytes - a.Bytes
}

// Offline statistics use issue order, not JSONL arrival order. Readback
// balances are per session, independent of the compaction epoch.
func replayAccounting(rows []liveCompactMetadataRecord, idx sampleIndex) []InputAccount {
	type cohort struct {
		harness, route string
		window         int
		provider       uint64
	}
	type owner struct {
		harness, session string
		process          int64
		generation       uint64
	}
	type accumulator struct {
		*InputAccount
		sessions map[string]*ForecastGroup
	}
	var ordered []*liveCompactMetadataRecord
	for i := range rows {
		ordered = append(ordered, &rows[i])
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.ProcessEpoch != b.ProcessEpoch {
			return a.ProcessEpoch < b.ProcessEpoch
		}
		return a.RequestSequence < b.RequestSequence
	})
	last := make(map[owner]*liveCompactMetadataRecord)
	groups := make(map[cohort]*accumulator)
	var keys []cohort
	for _, r := range ordered {
		k := cohort{r.Harness, r.Route, r.WindowTokens, 0}
		if r.Projection != nil {
			k.provider = r.Projection.RouteBucket
		}
		a := groups[k]
		if a == nil {
			a = &accumulator{InputAccount: &InputAccount{Harness: k.harness, Route: k.route, Window: k.window, RouteBucket: k.provider, FirstTS: r.TS, LastTS: r.TS,
				ByAction: map[string]*ActionUsage{}, Missing: map[string]int{}, Excluded: map[string]int{}, ByPath: map[string]*ForecastGroup{},
				StreamDetails: map[string]int{}, Terminal: map[string]int{}, Gateway: map[string]int{}, Recovery: map[string]int{}, History: map[string]int{},
				ExtraExcluded: map[string]int{}, ExtraByPath: map[string]*ForecastGroup{}},
				sessions: map[string]*ForecastGroup{}}
			groups[k] = a
			keys = append(keys, k)
		}
		action := accountingAction(r.Folds)
		pair := idx.pairing(r)
		duplicate := idx.duplicate(r)
		a.addUsage(r, action, pair, duplicate)
		a.addOutcome(r)
		id := owner{r.Harness, r.SessionBucket, r.ProcessEpoch, r.Generation}
		if duplicate || !identified(r) || r.RequestSequence == 0 {
			a.ReadBacks.Unknown++
			delete(last, id)
		} else {
			a.ReadBacks.add(last[id], r)
			last[id] = r
		}
		if reason := forecastExclusion(r, pair, action); reason != "" {
			a.Excluded[reason]++
			addCapacityExtra(a.InputAccount, idx, r, pair, action)
			continue
		}
		path := action + "_adjacent"
		if r.SampleSequence-r.Projection.BaseSequence > 1 {
			path = action + "_gap"
		}
		if a.ByPath[path] == nil {
			a.ByPath[path] = &ForecastGroup{}
		}
		if a.sessions[r.SessionBucket] == nil {
			a.sessions[r.SessionBucket] = &ForecastGroup{}
		}
		a.Forecast.add(r)
		a.ByPath[path].add(r)
		a.sessions[r.SessionBucket].add(r)
		if metadataHoldout(r.SessionBucket) {
			a.Holdout.add(r)
		}
	}
	var out []InputAccount
	for _, key := range keys {
		a := groups[key]
		a.Forecast.finalize()
		a.ExtraForecast.finalize()
		a.Holdout.finalize()
		for _, g := range a.ByPath {
			g.finalize()
		}
		for _, g := range a.ExtraByPath {
			g.finalize()
		}
		a.EligibleSessions = len(a.sessions)
		var sessions []string
		for s := range a.sessions {
			sessions = append(sessions, s)
		}
		sort.Strings(sessions)
		for _, s := range sessions {
			g := a.sessions[s]
			g.finalize()
			a.MaxSessionShare = max(a.MaxSessionShare, float64(g.Samples)/float64(a.Forecast.Samples))
			a.BySession = append(a.BySession, *g)
		}
		out = append(out, *a.InputAccount)
	}
	return out
}
