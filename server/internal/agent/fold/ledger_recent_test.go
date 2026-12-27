package fold

import "testing"

func TestRecentFoldsSeparateLegacyAndFirstForward(t *testing.T) {
	rows := []LedgerEntry{
		{Blocks: 10},
		{Blocks: 3, NewBlocks: 2},
		{Blocks: 3, StickyNetSavingsTokens: 1900},
		{FirstForward: &FirstForwardLedger{Blocks: 1}},
	}
	r := SummarizeLedger(rows).RecentFolds
	if r == nil || r.Requests != 3 || r.NewBatches != 1 || r.ReusedOnly != 1 || r.LatestKind != "unknown" {
		t.Fatalf("recent=%+v", r)
	}
	if SummarizeLedger(rows[:3]).RecentFolds.LatestKind != "reused" || SummarizeLedger(rows[:2]).RecentFolds.LatestKind != "new" {
		t.Fatal("wrong latest kind")
	}
	if SummarizeLedger(nil).RecentFolds != nil {
		t.Fatal("empty history")
	}
}
