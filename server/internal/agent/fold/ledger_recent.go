package fold

// RecentFolds counts historical fold requests only. First-forward-only rows,
// including archive failures, must not be reported as historical reuse.
type RecentFolds struct {
	Requests   int    `json:"requests"`
	NewBatches int    `json:"new_batches"`
	ReusedOnly int    `json:"reused_only"`
	LatestKind string `json:"latest_kind"`
}

func summarizeRecent(entries []LedgerEntry) *RecentFolds {
	if len(entries) == 0 {
		return nil
	}
	r := new(RecentFolds)
	for _, entry := range entries {
		r.LatestKind = "unknown"
		if entry.Blocks <= 0 {
			continue
		}
		r.Requests++
		switch {
		case entry.NewBlocks > 0 && entry.NewBlocks <= entry.Blocks:
			r.NewBatches++
			r.LatestKind = "new"
		case entry.NewBlocks == 0 && (entry.StickyNetSavingsTokens > 0 || entry.PolicyReason != ""):
			r.ReusedOnly++
			r.LatestKind = "reused"
		}
	}
	return r
}
