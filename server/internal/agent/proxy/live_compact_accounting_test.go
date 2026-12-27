package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func accountingFixture() []liveCompactMetadataRecord {
	rows := followupFixture()
	for i := range rows {
		r := &rows[i]
		r.WindowTokens = 200000
		r.ProjectedTokens = 51000
		r.Projection = &metadataProjection{Completion: uint64(i + 1), RouteBucket: 8, BaseSequence: r.SampleSequence - 1, Paired: 50000, Tail: 49900, Pressure: 50000, Acceptance: "accepted", Reason: "ok", FreshEstimate: 300, RebuildLimit: 8000, OutputPresent: true}
		r.Usage.Output = 30
		r.ReadBacks = fold.FirstForwardReadStats{Reads: i + 4, UniqueReads: i + 4, Bytes: int64(500 * (i + 4))}
	}
	rows[0].Projection.Reason = "initial"
	rows[0].Projection.BaseSequence = 0
	rows[0].Projection.FreshEstimate = -1
	rows[3].Folds = metadataFolds{}
	rows[3].Usage.ContextTokens = 49999
	rows[3].ActualContextTokens = 49999
	rows[3].Usage.RewriteTokens = 999
	return rows
}

func TestAccountingSplitAndPrice(t *testing.T) {
	rows := accountingFixture()
	rows[0], rows[3] = rows[3], rows[0]
	got := followupSummary(t, rows).Accounting
	if len(got) != 1 {
		t.Fatalf("groups=%+v", got)
	}
	a := got[0]
	if a.Complete != 4 || a.TotalInput != 199999 || a.CacheRead != 187000 || a.CacheWrite != 8000 ||
		a.EstimatedFresh != 900 || a.EstimatedRebuild != 8000 || a.Unattributed != 4099 ||
		a.EstimatedFresh+a.EstimatedRebuild+a.Unattributed != a.TotalInput-a.CacheRead ||
		a.Output != 120 || a.OutputSamples != 4 || a.ReadBacks.Reads != 3 || a.ReadBacks.Bytes != 1500 || a.ReadBacks.Unknown != 1 {
		t.Fatalf("account=%+v", a)
	}
	price := a.Price(.1, 1.25)
	if price.Low != 33699 || price.High != price.Low {
		t.Fatalf("price=%+v", price)
	}
}

func TestAccountingProtocolAndMissing(t *testing.T) {
	for _, route := range []string{liveCompactRouteMessages, liveCompactRouteResponses, liveCompactRouteChat} {
		rows := accountingFixture()
		for i := range rows {
			r := &rows[i]
			r.Route = route
			r.CacheWritePresent = false
			r.Usage.CacheWrite = 0
			r.Projection.OutputPresent = false
		}
		rows[0].CacheReadPresent = false
		rows[1].Usage.CacheRead = 50001
		rows[2].CacheReadPresent = true
		rows[2].Usage.CacheRead = 0
		rows[2].Usage.RewriteTokens = 50000
		rows[3].Projection.Acceptance = "invalid_usage"
		a := followupSummary(t, rows).Accounting[0]
		if route == liveCompactRouteMessages {
			if a.Complete != 0 {
				t.Fatal("invented Messages input", a)
			}
			continue
		}
		if a.Complete != 1 || a.TotalInput != 50000 || a.CacheRead != 0 || a.UnknownWriteTokens != 50000 || a.OutputSamples != 0 || a.EstimatedRebuild != 0 {
			t.Fatal(a)
		}
		price := a.Price(.1, 1.25)
		if price.Low != 50000 || price.High != 62500 {
			t.Fatal(price)
		}
	}
}

func TestForecastSameInputOnly(t *testing.T) {
	rows := accountingFixture()
	got := followupSummary(t, rows)
	a := got.Accounting[0]
	if a.Excluded["new_history"] != 1 || a.Excluded["initial"] != 1 || a.Forecast.Samples != 2 || a.Forecast.PressureHits != 1 ||
		a.Forecast.Live.P95 != 1001 || a.Forecast.Live.FalsePositive != 1 || a.Forecast.Paired.P95 != 1 || a.Forecast.Tail.NewFalseNegative != 1 ||
		a.ByPath["reuse_adjacent"].Samples != 1 || a.ByPath["original_adjacent"].Samples != 1 || a.MaxSessionShare != 1 || len(a.BySession) != 1 {
		t.Fatalf("%+v", a)
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(string(encoded), "fixture") {
		t.Fatalf("private id: %v", err)
	}
	rows[3].Folds = metadataFolds{Changed: true, FirstForwardNew: 1}
	a = followupSummary(t, rows).Accounting[0]
	if a.Excluded["new_first_forward"] != 1 || a.Forecast.Samples != 1 {
		t.Fatal(a)
	}
}

func TestForecastContinuity(t *testing.T) {
	for name, mutate := range map[string]func(*liveCompactMetadataRecord){
		"duplicate sample":  func(r *liveCompactMetadataRecord) { r.SampleSequence-- },
		"duplicate request": func(r *liveCompactMetadataRecord) { r.RequestSequence -= 5 },
		"generation":        func(r *liveCompactMetadataRecord) { r.Generation++ },
		"epoch":             func(r *liveCompactMetadataRecord) { r.CompactionEpoch++ },
		"window":            func(r *liveCompactMetadataRecord) { r.WindowTokens++ },
		"provider":          func(r *liveCompactMetadataRecord) { r.Projection.RouteBucket++ },
		"branch":            func(r *liveCompactMetadataRecord) { r.Projection.Reason = "branch" },
		"failed":            func(r *liveCompactMetadataRecord) { r.HTTPStatus = 502 },
		"stale":             func(r *liveCompactMetadataRecord) { r.Projection.Acceptance = "stale" },
		"late":              func(r *liveCompactMetadataRecord) { r.Projection.Completion = 1 },
		"future":            func(r *liveCompactMetadataRecord) { r.Projection.BaseSequence = r.SampleSequence + 1 },
		"legacy":            func(r *liveCompactMetadataRecord) { r.Projection = nil },
	} {
		t.Run(name, func(t *testing.T) {
			rows := accountingFixture()[:3]
			mutate(&rows[2])
			got := followupSummary(t, rows)
			for _, a := range got.Accounting {
				if a.Forecast.Samples != 0 {
					t.Fatal(a)
				}
			}
			if got.Followups["claude"].StickyFollowups != 0 {
				t.Fatalf("bad linkage %+v", got.Followups)
			}
		})
	}
}

func TestForecastGapAndCounters(t *testing.T) {
	rows := accountingFixture()
	rows[2].Projection.Acceptance = "missing"
	rows[3].Projection.BaseSequence = rows[1].SampleSequence
	rows[3].ReadBacks = fold.FirstForwardReadStats{}
	a := followupSummary(t, rows).Accounting[0]
	if a.ByPath["original_gap"].Samples != 1 || a.ReadBacks.Unknown != 2 || a.ReadBacks.Reads != 2 {
		t.Fatal(a)
	}
	rows[3].Projection = nil
	a = followupSummary(t, rows).Accounting[1]
	if a.RouteBucket != 0 || a.Excluded["legacy"] != 1 || a.Forecast.Samples != 0 {
		t.Fatal(a)
	}
}

func TestAccountingLegacyAndBoundedMiss(t *testing.T) {
	rows := followupFixture()
	a := followupSummary(t, rows).Accounting[0]
	if a.EstimatedFresh != 0 || a.EstimatedRebuild != 0 || a.Unattributed != 13000 || a.OutputSamples != 0 || a.ReadBacks.Unknown != len(rows) || a.Forecast.Samples != 0 {
		t.Fatal(a)
	}
	for _, tc := range []struct {
		fresh, limit         int
		gotFresh, gotRebuild int64
	}{
		{-1, 8000, 0, 0},
		{4000, -1, 4000, 0},
		{4000, 8000, 4000, 6000},
		{12000, 8000, 10000, 0},
	} {
		rows = accountingFixture()[:2]
		rows[1].Projection.FreshEstimate = tc.fresh
		rows[1].Projection.RebuildLimit = tc.limit
		a = followupSummary(t, rows).Accounting[0]
		if a.EstimatedFresh != tc.gotFresh || a.EstimatedRebuild != tc.gotRebuild || a.EstimatedFresh+a.EstimatedRebuild+a.Unattributed != 11000 {
			t.Fatal(a)
		}
	}
}

func TestAccountingSessionHoldoutAndIndependentCapacity(t *testing.T) {
	one, two := accountingFixture(), accountingFixture()[:3]
	for i := range two {
		r := &two[i]
		r.Generation++
		r.SessionBucket = "another"
		r.RequestSequence++
		r.Projection.Completion += 100
	}
	rows := append(one, two...)
	for i := range rows {
		rows[i].Route = liveCompactRouteResponses
		rows[i].CacheReadPresent = false
		rows[i].Usage.CacheRead = 0
	}
	a := followupSummary(t, rows).Accounting[0]
	want := 0
	if metadataHoldout("fixture") {
		want += 2
	}
	if metadataHoldout("another") {
		want++
	}
	if a.EligibleSessions != 2 || len(a.BySession) != 2 || a.MaxSessionShare != 2.0/3 || a.Holdout.Samples != want ||
		a.Complete != 0 || a.Forecast.Samples != 3 || a.ReadBacks.Reads != 5 {
		t.Fatal(a)
	}
}

func TestForecastMissingPressureDoesNotMeanZeroError(t *testing.T) {
	rows := accountingFixture()[:3]
	rows[2].Projection.Pressure = 0
	a := followupSummary(t, rows).Accounting[0]
	b, err := json.Marshal(a.Forecast)
	if err != nil || a.Excluded["unknown_pressure"] != 1 || strings.Contains(string(b), "absolute_error_p95") {
		t.Fatal(a, string(b))
	}
}

func TestAccountingCountsInterruptedSuccessStatus(t *testing.T) {
	rows := accountingFixture()
	rows[0].Interrupted = true
	if successfulRequest(&rows[0]) {
		t.Fatal("SSE failure counted as success")
	}
}
