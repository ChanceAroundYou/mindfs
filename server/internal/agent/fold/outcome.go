package fold

// Outcome is what one Fold call did.
type Outcome struct {
	// HistoryID is a process-local fingerprint of historical pointers and
	// their positions. Never persist it or include it in diagnostics.
	HistoryID uint64 `json:"-"`
	// ForwardEstimate is computed by the mandatory structural validation scan.
	ForwardEstimate int
	// Prefix is valid for a verified forward without a new historical rewrite.
	Prefix PrefixStamp
	// Body is the rewritten request, or the original body when nothing was
	// folded or anything failed.
	Body   []byte
	Folded bool
	// FoldedBlocks, FoldedTokens, FoldedBytes describe what the forwarded body
	// replaces: sticky and newly committed together. They describe the body,
	// not this request's decisions.
	FoldedBlocks int
	FoldedTokens int
	FoldedBytes  int
	// StickyBlocks were folded because the session had already committed to
	// them; NewBlocks were committed by this request.
	StickyBlocks int
	NewBlocks    int
	// NewTokens is the estimated size of the blocks this request committed, so
	// the ledger can report "this turn folded 8.3k tokens" instead of only how
	// many blocks moved. Sticky blocks are not counted here.
	NewTokens int
	// NewNetTokens is the estimated token saving of newly committed blocks
	// after subtracting the encoded pointer card. StickyNetTokens is the same
	// figure for reused committed blocks; keeping them separate prevents a
	// sticky rewrite from being counted as new fold cost or new savings.
	NewNetTokens    int
	StickyNetTokens int
	// PendingNetTokens / PendingCandidates describe the active hot-cache
	// accumulation at decision time. EarliestModified is the minimum byte
	// offset of an applied replacement, or -1 when the body was untouched.
	PendingNetTokens     int
	PendingCandidates    int
	EarliestModified     int
	PolicyReason         string
	DelayReason          string
	RequestsSinceCommit  int
	BatchInterval        int
	NetSavingsThreshold  int
	FallbackTarget       int
	TriggerLatched       bool
	ColdTriggerLatched   bool
	Window               int
	WindowSource         string
	CacheState           string
	WindowEmergencyToken int
	CacheUnknown         bool
	// Phase 2 selection diagnostics. Estimated fields are marked missing with
	// -1 and a source value; they are never presented as observations.
	SelectionStrategy         string
	SelectionEvaluations      int
	SelectionRejections       SelectionRejections
	PolicyShadows             *PolicyShadows
	SelectionMicros           int64
	SelectionNanos            int64
	EstimatedRebuildTokens    int
	EstimatedRebuildSource    string
	EstimatedRebuildEarliest  int
	EstimatedNetBenefitTokens int
	// NewEarliestModified is the earliest offset among newly folded blocks
	// (sticky replacements excluded), or -1. It is the offset the Phase 2
	// rebuild estimate applies to.
	NewEarliestModified int
	// Plan is the body composition the planner saw: which bytes could never be
	// folded, and which it was willing to fold. Diagnostic only.
	Plan PlanStats
	// Skipped counts candidates that were eligible but not folded (decode
	// failure, multi-part content, archive failure, pointer not smaller).
	Skipped int
	// Candidates is how many blocks the planner was willing to fold. Zero means
	// the request had nothing to act on — which is what keeps a PostCompact cold
	// signal alive for the next request.
	Candidates int
	// ArchiveFailures counts blocks left alone because the archive write
	// failed. Non-zero means folding is degraded, not that the request is
	// wrong.
	ArchiveFailures int
	// Verdict is the gate decision, for the log. Block is true whenever Body is
	// the original.
	Verdict Verdict
	// Estimated is the pre-fold size of the request; Projected is the rail
	// input in upstream tokens when calibration is available.
	Estimated  int
	Projected  int
	Cold       bool
	ColdReason string
	// Model is the model id the adapter read from the body, for log lines that
	// need to name it (the unknown-alias warning).
	Model string
	// GuardUnknownModel is set when the adapter could not classify the request's
	// model. The caller owns the per-session dedupe of the log line.
	GuardUnknownModel bool
	// FirstForward is the Phase 3 first-forward accounting, separate from the
	// historical Folded*/New* counters above.
	FirstForward *FirstForwardLedger
}
