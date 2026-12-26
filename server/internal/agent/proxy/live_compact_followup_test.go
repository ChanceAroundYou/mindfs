package proxy

import (
	"bytes"
	"encoding/json"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func followupFixture() []liveCompactMetadataRecord {
	rows := make([]liveCompactMetadataRecord, 4)
	for i := range rows {
		rows[i] = liveCompactMetadataRecord{
			SchemaVersion: 1, Evidence: "observed", MainRequest: true, SessionBucket: "fixture", Harness: "claude", Route: "messages",
			ProcessEpoch: 42, Generation: 3, CompactionEpoch: 1, SampleSequence: uint64(10 + i), RequestSequence: uint64(10 + 5*i), Completed: true, HTTPStatus: 200,
			CacheStateAfter: fold.CacheHot, CacheReadPresent: true, CacheWritePresent: true, UsageProvenance: fold.UsageProvenanceRelay,
			ActualContextTokens: 50000, Usage: fold.Usage{Source: fold.UsageSourceResponse, ContextTokens: 50000, CacheRead: 49000, RewriteTokens: 1000},
		}
	}
	rows[1].Usage.CacheRead = 40000
	rows[1].Usage.RewriteTokens = 10000
	rows[1].Usage.CacheWrite = 8000
	rows[1].Folds = metadataFolds{Changed: true, NewBlocks: 1, FoldApplied: true, WireSavedBytes: 40000}
	rows[1].Cost.NewNetTokens = 10000
	for i := 2; i < len(rows); i++ {
		rows[i].Folds = metadataFolds{Changed: true, StickyBlocks: 1, FoldApplied: true}
		rows[i].Cost.StickyNetTokens = 10000
	}
	return rows
}

func followupSummary(t *testing.T, rows []liveCompactMetadataRecord) MetadataReplaySummary {
	t.Helper()
	var buf bytes.Buffer
	for _, r := range rows {
		if err := json.NewEncoder(&buf).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := ReplayMetadataFile(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

func TestReplayFoldFollowup(t *testing.T) {
	rows := followupFixture()
	rows[0], rows[3] = rows[3], rows[0]
	got := followupSummary(t, rows).Followups["claude"]
	if got.NewBatches != 1 || got.WithBaseline != 1 || got.WithNext != 1 || got.StickyFollowups != 2 || got.UncachedDelta != 9000 || got.NextUncachedDelta != 0 || got.CacheWriteTokens != 8000 || got.EstimatedReuseTokens != 20000 || got.WireSavedBytes != 40000 {
		t.Fatalf("replay=%+v", got)
	}
}

func TestReplayFoldFollowupRequiresContinuity(t *testing.T) {
	for name, mutate := range map[string]func(*liveCompactMetadataRecord){
		"process":      func(r *liveCompactMetadataRecord) { r.ProcessEpoch++ },
		"session":      func(r *liveCompactMetadataRecord) { r.SessionBucket = "other" },
		"generation":   func(r *liveCompactMetadataRecord) { r.Generation++ },
		"epoch":        func(r *liveCompactMetadataRecord) { r.CompactionEpoch++ },
		"route":        func(r *liveCompactMetadataRecord) { r.Route = "responses" },
		"sequence gap": func(r *liveCompactMetadataRecord) { r.SampleSequence += 10 },
		"failed":       func(r *liveCompactMetadataRecord) { r.HTTPStatus = 502 },
		"ambiguous":    func(r *liveCompactMetadataRecord) { r.CacheStateAfter = fold.CacheUnobserved },
		"missing":      func(r *liveCompactMetadataRecord) { r.CacheReadPresent = false },
		"no sticky":    func(r *liveCompactMetadataRecord) { r.Folds.StickyBlocks = 0 },
		"new batch":    func(r *liveCompactMetadataRecord) { r.Folds.NewBlocks = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			rows := followupFixture()
			mutate(&rows[2])
			got := followupSummary(t, rows).Followups["claude"]
			if got.StickyFollowups != 0 || got.WithNext != 0 {
				t.Fatalf("crossed boundary: %+v", got)
			}
		})
	}
}

func TestReplayFoldFollowupMissingAndDuplicate(t *testing.T) {
	rows := followupFixture()
	rows[1].CacheWritePresent = false
	rows[1].Usage.CacheWrite = 0
	got := followupSummary(t, append(rows, rows[2])).Followups["claude"]
	if got.MissingWrite != 1 || got.WithNext != 0 {
		t.Fatalf("misattribution: %+v", got)
	}
	rows[1].ProcessEpoch = 0
	got = followupSummary(t, rows).Followups["claude"]
	if got.Unlinked != 1 || got.WithBaseline != 0 {
		t.Fatalf("linked legacy metadata: %+v", got)
	}
}

func TestFollowupSensitivitySeparatesMissingWrites(t *testing.T) {
	rows := followupFixture()
	s := followupSummary(t, rows).Followups["claude"]
	// 30k estimated saved at 10% read price, 9k extra uncached input
	// relative to previous request, including 8k cache creation at 1.25x.
	if s.Sensitivity.Batches != 1 || s.Sensitivity.NetEquivalent(0.1, 1.25) != -7100 {
		t.Fatalf("sensitivity=%+v", s.Sensitivity)
	}
	rows[1].CacheWritePresent = false
	rows[1].Usage.CacheWrite = 0
	s = followupSummary(t, rows).Followups["claude"]
	if s.Sensitivity.Batches != 0 || s.WithBaseline != 1 {
		t.Fatalf("silently zero-filled writes: %+v", s)
	}
}
