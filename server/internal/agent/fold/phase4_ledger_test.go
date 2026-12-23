package fold

import (
	"encoding/json"
	"testing"
)

func TestLedgerSummaryPhase4SplitsObservedTermsAndKeepsLegacy(t *testing.T) {
	legacy := ledgerTestEntry(100)
	legacy.ReqBytes = 1000
	legacy.SavedBytes = 200
	legacy.RewriteTokens = 40
	legacy.UsageSource = ""

	modern := ledgerTestEntry(200)
	modern.ReqBytes = 2000
	modern.FoldedBytes = 1700
	modern.SavedBytes = 300
	modern.UncompactedBytes = 2000
	modern.UncompactedTokensEst = 500
	modern.WireNetSavedBytes = 300
	modern.WireNetSavedTokensEst = 80
	modern.RewriteTokens = 350
	modern.UsageSource = UsageSourceResponse
	modern.NonCachedInputTokens = 100
	modern.NonCachedInputSource = "response_usage"
	modern.AttributedRebuildTokens = 250
	modern.AttributedRebuildSource = "cache_creation"

	missing := ledgerTestEntry(300)
	missing.RewriteTokens = -1
	missing.UsageSource = UsageSourceMissing
	missing.NonCachedInputTokens = -1
	missing.NonCachedInputSource = "usage_missing"
	missing.AttributedRebuildTokens = -1
	missing.AttributedRebuildSource = "usage_missing"

	summary := SummarizeLedger([]LedgerEntry{legacy, modern, missing})
	if summary.TotalUncompactedBytes != 4000 || summary.TotalWireNetSavedBytes != 800 {
		t.Fatalf("denominator/wire bytes = %d/%d, want 4000/800",
			summary.TotalUncompactedBytes, summary.TotalWireNetSavedBytes)
	}
	if summary.TotalUncompactedTokens != 500 || summary.UncompactedTokenSamples != 1 {
		t.Fatalf("uncompacted tokens = %d samples=%d", summary.TotalUncompactedTokens, summary.UncompactedTokenSamples)
	}
	if summary.TotalWireNetSavedTokens != 80 || summary.WireNetTokenSamples != 1 {
		t.Fatalf("wire net tokens = %d samples=%d", summary.TotalWireNetSavedTokens, summary.WireNetTokenSamples)
	}
	if summary.TotalNonCachedInputTokens != 100 || summary.NonCachedInputSamples != 1 {
		t.Fatalf("non-cached input = %d samples=%d", summary.TotalNonCachedInputTokens, summary.NonCachedInputSamples)
	}
	if summary.TotalAttributedRebuildTokens != 250 || summary.AttributedRebuildSamples != 1 {
		t.Fatalf("attributed rebuild = %d samples=%d", summary.TotalAttributedRebuildTokens, summary.AttributedRebuildSamples)
	}
	if summary.TotalRewriteTokens != 390 || summary.RewriteSamples != 2 {
		t.Fatalf("legacy rewrite compatibility = %d samples=%d", summary.TotalRewriteTokens, summary.RewriteSamples)
	}
}

func TestLedgerLegacyRowJSONOmitsNewObservations(t *testing.T) {
	raw := []byte(`{"ts":1,"mode":"on","req_bytes":1200,"saved_bytes":250,"req_tokens_est":300,"forward_tokens_est":240,"rewrite_tokens":90,"usage_source":"response"}`)
	var row LedgerEntry
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	summary := SummarizeLedger([]LedgerEntry{row})
	if summary.NonCachedInputSamples != 0 || summary.AttributedRebuildSamples != 0 {
		t.Fatalf("legacy row invented new samples: %+v", summary)
	}
	if summary.TotalUncompactedBytes != 1200 || summary.TotalWireNetSavedBytes != 250 ||
		summary.TotalUncompactedTokens != 300 || summary.TotalWireNetSavedTokens != 60 {
		t.Fatalf("legacy fallback totals wrong: %+v", summary)
	}
}

func TestFirstForwardReadStatsDeduplicateInterfaceAndToolSignals(t *testing.T) {
	var stats FirstForwardReadStats
	stats.Add(FirstForwardReadEvent{Source: FirstForwardReadSourceInterface, Archive: "a.txt", Offset: 0, Limit: 0, Returned: 10, Total: 10, OK: true})
	stats.Add(FirstForwardReadEvent{Source: FirstForwardReadSourceTool, Archive: "a.txt", Offset: 0, Limit: 0, OK: true})
	stats.Add(FirstForwardReadEvent{Source: FirstForwardReadSourceTool, Archive: "a.txt", Offset: 10, Limit: 5, OK: true})
	if stats.Reads != 1 || stats.InterfaceReads != 1 || stats.ToolReads != 2 {
		t.Fatalf("source counts = reads:%d interface:%d tool:%d", stats.Reads, stats.InterfaceReads, stats.ToolReads)
	}
	if stats.UniqueReads != 2 || stats.DuplicateReads != 1 {
		t.Fatalf("dedupe = unique:%d duplicate:%d", stats.UniqueReads, stats.DuplicateReads)
	}
	cloned := stats.Clone()
	cloned.Add(FirstForwardReadEvent{Source: FirstForwardReadSourceInterface, Archive: "b.txt", OK: true})
	if stats.UniqueReads != 2 {
		t.Fatalf("clone mutated original maps: %+v", stats)
	}

	state := NewFirstForwardState(nil)
	state.RestoreReadSignals(stats)
	if !state.HasToolReadbackSignal(FirstForwardReadSignal{Archive: "a.txt", Offset: 10, Limit: 5}) {
		t.Fatal("restored tool signal missing")
	}
	if state.NoteToolReadbackSignal(FirstForwardReadSignal{Archive: "a.txt"}) {
		t.Fatal("restored full-archive tool signal must not be recorded twice")
	}
	if !state.NoteToolReadbackSignal(FirstForwardReadSignal{Archive: "b.txt"}) {
		t.Fatal("new tool signal should be recorded once")
	}
}
