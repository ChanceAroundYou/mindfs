package proxy

import "testing"

// Legacy and unknown stream_outcome values stay unknown; terminal detail is
// never backfilled from Completed, Interrupted or HTTP status alone.
func TestTerminalClassificationBuckets(t *testing.T) {
	rows := accountingFixture()
	rows[0].StreamOutcome = "complete"
	rows[1].StreamOutcome = "complete_read_canceled"
	rows[2].StreamOutcome = "missing_terminal"
	rows[3].StreamOutcome = ""
	rows[3].Completed, rows[3].Interrupted = false, true
	a := followupSummary(t, rows).Accounting[0]
	if a.HTTP200 != 4 || a.Terminal["usage"] != 2 || a.Terminal["failed"] != 0 || a.Terminal["unknown"] != 2 || a.StreamDetails["missing_terminal"] != 1 ||
		a.Terminal["usage"]+a.Terminal["failed"]+a.Terminal["unknown"] != a.HTTP200 {
		t.Fatalf("terminal=%+v", a)
	}
	rows[0].StreamOutcome = "encoded"
	rows[1].StreamOutcome = "unobserved"
	rows[2].StreamOutcome = "some_new_upstream_value"
	a = followupSummary(t, rows).Accounting[0]
	if a.Terminal["unknown"] != 4 || a.Terminal["usage"] != 0 || a.Terminal["failed"] != 0 {
		t.Fatalf("backfilled or guessed: %+v", a)
	}
	rows[0].HTTPStatus = 502
	a = followupSummary(t, rows).Accounting[0]
	if a.HTTP200 != 3 || a.Failed != 2 {
		t.Fatalf("denominator: %+v", a)
	}
}

// The first-response gateway class and the recovery outcome are counted
// separately from the final stream state.
func TestGatewayAndRecoverySeparate(t *testing.T) {
	rows := accountingFixture()
	rows[0].StreamOutcome = "complete"
	rows[0].GatewayClass = "wrapped_invalid_encrypted"
	rows[0].Recovery = "replaced"
	rows[1].GatewayClass = "unmatched"
	rows[1].Recovery = "retry_failed"
	rows[2].StreamOutcome = "write_error"
	a := followupSummary(t, rows).Accounting[0]
	if a.Gateway["wrapped_invalid_encrypted"] != 1 || a.Gateway["unmatched"] != 1 || len(a.Gateway) != 2 ||
		a.Recovery["replaced"] != 1 || a.Recovery["retry_failed"] != 1 || len(a.Recovery) != 2 {
		t.Fatalf("gateway=%+v recovery=%+v", a.Gateway, a.Recovery)
	}
	if a.Terminal["usage"] != 1 || a.Terminal["failed"] != 1 || a.Terminal["unknown"] != 2 {
		t.Fatalf("final state merged with first response: %+v", a)
	}
}

// History detail counts stay independent from response rejection and missing
// usage, so a usage gap cannot mask a history problem.
func TestHistoryDetailIndependentOfRejections(t *testing.T) {
	rows := accountingFixture()
	rows[0].Projection.HistoryDetail = "format_only"
	rows[1].Projection.HistoryDetail = "prefix_changed"
	a := followupSummary(t, rows).Accounting[0]
	if a.History["format_only"] != 1 || a.History["prefix_changed"] != 1 || len(a.History) != 2 {
		t.Fatalf("history=%+v", a.History)
	}
	if a.Complete != 4 || len(a.Missing) != 0 || a.Excluded["initial"] != 1 || a.Excluded["new_history"] != 1 {
		t.Fatalf("history counts coupled to rejections: %+v", a)
	}
}

func capacityExtraFixture() []liveCompactMetadataRecord {
	rows := accountingFixture()
	rows[2].Projection.Reason = "history_changed"
	rows[2].Projection.CapacityMatch = "whitespace"
	rows[2].Projection.HistoryDetail = "format_only"
	return rows
}

// The extra group replaces prefix eligibility only: it stays exclusive from
// the strict forecast, keeps the strict rejection caliber, and never enters
// cache heat or cost attribution. The control is the same history mismatch
// without the shadow capacity match.
func TestCapacityExtraExclusiveAndConserved(t *testing.T) {
	control := accountingFixture()
	control[2].Projection.Reason = "history_changed"
	control[2].Projection.HistoryDetail = "format_only"
	c := followupSummary(t, control).Accounting[0]
	a := followupSummary(t, capacityExtraFixture()).Accounting[0]
	if a.Forecast.Samples != c.Forecast.Samples || a.Excluded["history_changed"] != 1 ||
		a.ExtraForecast.Samples != 1 || len(a.ExtraExcluded) != 0 ||
		a.ExtraByPath["reuse_adjacent"].Samples != 1 || a.History["format_only"] != 1 ||
		c.ExtraForecast.Samples != 0 || len(c.ExtraExcluded) != 0 {
		t.Fatalf("extra=%+v strict=%+v", a.ExtraForecast, a.Excluded)
	}
	if a.Complete != c.Complete || a.TotalInput != c.TotalInput || a.EstimatedFresh != c.EstimatedFresh ||
		a.EstimatedRebuild != c.EstimatedRebuild || a.Unattributed != c.Unattributed || a.CacheRead != c.CacheRead {
		t.Fatalf("attribution changed: %+v vs %+v", a, c)
	}
	rows := capacityExtraFixture()
	rows[2].Projection.BaseSequence = rows[2].SampleSequence - 2
	a = followupSummary(t, rows).Accounting[0]
	if a.ExtraByPath["reuse_gap"] == nil || a.ExtraByPath["reuse_gap"].Samples != 1 || a.ExtraByPath["reuse_adjacent"] != nil {
		t.Fatalf("gap split: %+v", a.ExtraByPath)
	}
}

func TestCapacityExtraRejections(t *testing.T) {
	type testCase struct {
		name   string
		mutate func([]liveCompactMetadataRecord)
		strict string
		extra  string
	}
	cases := []testCase{
		{"replaced body", func(rows []liveCompactMetadataRecord) { rows[2].Recovery = "replaced" }, "history_changed", "recovery_replaced"},
		{"base replaced", func(rows []liveCompactMetadataRecord) { rows[1].Recovery = "replaced_twice" }, "history_changed", "baseline_mismatch"},
		{"later baseline", func(rows []liveCompactMetadataRecord) { rows[2].Projection.BaseSequence = rows[3].SampleSequence }, "history_changed", "invalid_baseline"},
		{"completion", func(rows []liveCompactMetadataRecord) { rows[1].Projection.Completion = 4 }, "history_changed", "baseline_mismatch"},
		{"provenance", func(rows []liveCompactMetadataRecord) { rows[1].UsageProvenance = ""; rows[2].UsageProvenance = "" }, "history_changed", "unknown_provenance"},
		{"session", func(rows []liveCompactMetadataRecord) { rows[1].SessionBucket = "other" }, "history_changed", "baseline_unavailable"},
		{"base untrusted", func(rows []liveCompactMetadataRecord) { rows[1].Usage.CacheRead = 50001 }, "history_changed", "baseline_mismatch"},
		{"base branch", func(rows []liveCompactMetadataRecord) { rows[1].CompactionEpoch++ }, "history_changed", "baseline_unavailable"},
		{"no prediction", func(rows []liveCompactMetadataRecord) { rows[2].Projection.Paired = 0 }, "history_changed", "unknown_prediction"},
		{"new history", func(rows []liveCompactMetadataRecord) { rows[2].Folds = metadataFolds{Changed: true, NewBlocks: 1} }, "new_history", "new_history"},
		{"strict match", func(rows []liveCompactMetadataRecord) { rows[2].Projection.CapacityMatch = "strict" }, "history_changed", ""},
		{"interrupted", func(rows []liveCompactMetadataRecord) { rows[2].Projection.Acceptance = "interrupted" }, "response_interrupted", "response_interrupted"},
		{"unknown identity", func(rows []liveCompactMetadataRecord) { rows[2].Generation = 0 }, "unknown_identity", "unknown_identity"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rows := capacityExtraFixture()
			c.mutate(rows)
			a := followupSummary(t, rows).Accounting[0]
			if a.ExtraForecast.Samples != 0 || a.Excluded[c.strict] < 1 {
				t.Fatalf("strict caliber changed: %+v", a.Excluded)
			}
			if c.extra == "" {
				if len(a.ExtraExcluded) != 0 {
					t.Fatalf("non-candidate counted: %+v", a.ExtraExcluded)
				}
				return
			}
			if a.ExtraExcluded[c.extra] != 1 || len(a.ExtraExcluded) != 1 {
				t.Fatalf("admitted or leaked: %+v", a.ExtraExcluded)
			}
		})
	}
}

func TestCapacityMixedReplay(t *testing.T) {
	rows := capacityExtraFixture()
	rows[0].Projection = nil
	rows[2].StreamOutcome = "future_value"
	rows[2].GatewayClass = "future_value"
	rows[2].Projection.HistoryDetail = "future_value"
	rows = append(rows, rows[2])
	rows[1], rows[4] = rows[4], rows[1]
	summary := followupSummary(t, rows)
	records, excluded, eligible, duplicates := 0, 0, 0, 0
	for _, a := range summary.Accounting {
		records += a.Records
		eligible += a.Forecast.Samples
		duplicates += a.ExtraExcluded["duplicate"]
		for _, n := range a.Excluded {
			excluded += n
		}
		if a.ExtraForecast.Samples != 0 || a.Terminal["unknown"] != a.HTTP200 || a.StreamDetails["unknown"] != a.HTTP200 || a.History["future_value"] != 0 || a.Gateway["future_value"] != 0 {
			t.Fatal(a)
		}
	}
	if records != 5 || eligible+excluded != records || duplicates != 2 {
		t.Fatal(records, eligible, excluded, duplicates)
	}
}
