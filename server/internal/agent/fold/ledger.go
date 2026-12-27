package fold

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Per-session fold ledger.
//
// Purpose: the session page shows one chip — "this conversation is sending N
// bytes instead of M". That number has to survive a proxy restart, so it
// cannot live only in memory, and it must not be reconstructed by re-parsing
// history (the whole point of the fold is to stop doing that).
//
// Shape: one JSON line per folded request, appended, never rewritten while it
// fits. Fields are sizes and counters only — never message text, tool
// arguments, paths, or the session key itself (the key is hashed into the file
// name). The ledger lives next to the archive under <config-dir>/context/ and
// has the same trust boundary as the transcript.
//
// Rotation: a session that folds every turn writes a line every turn. At
// ledgerMaxBytes the file is replaced with its own tail, so the chip keeps
// showing recent history instead of growing without bound.
const (
	// LedgerDirName is the subdirectory of the archive directory that holds
	// the per-session ledgers.
	LedgerDirName   = "ledger"
	ledgerMaxBytes  = 4 << 20
	ledgerKeepLines = 2000
	ledgerReadLimit = 200
)

// LedgerEntry is one folded request. saved_bytes is the difference between
// what would have been sent and what was sent, for this request only; it is a
// snapshot, not something to sum across turns of the same fold.
type LedgerEntry struct {
	TS          int64  `json:"ts"`
	Mode        string `json:"mode"`
	ReqBytes    int    `json:"req_bytes"`
	FoldedBytes int    `json:"folded_bytes"`
	// ReqTokensEst and ForwardTokensEst measure the same two bodies in
	// estimated tokens (EstimateByteTokens), so the UI can show one unit
	// throughout: bytes are exact, tokens are ±30%, and only the kernel's
	// estimator can turn one into the other (bytes/4 is wrong for CJK).
	// Rows written before 2026-11-21 carry zero here; the reader must fall
	// back to bytes rather than infer a token count.
	ReqTokensEst     int `json:"req_tokens_est"`
	ForwardTokensEst int `json:"forward_tokens_est"`
	SavedBytes       int `json:"saved_bytes"`
	// Uncompacted* is the denominator before rewriting; WireNetSaved* is the
	// actual post-rewrite line/body saving (including pointer cards). Both are
	// explicit for the Phase 4 diagnostic; readers fall back to the legacy
	// req_bytes/saved_bytes fields for old rows.
	UncompactedBytes      int `json:"uncompacted_bytes,omitempty"`
	UncompactedTokensEst  int `json:"uncompacted_tokens_est,omitempty"`
	WireNetSavedBytes     int `json:"wire_net_saved_bytes,omitempty"`
	WireNetSavedTokensEst int `json:"wire_net_saved_tokens_est,omitempty"`
	// Blocks is the total number of folded blocks in this request, including
	// the sticky ones committed by earlier turns. NewBlocks is how many of
	// them this request committed, so the UI can tell "folded something now"
	// apart from "still carrying old folds". Rows written before 2026-11-21
	// carry zero here; the reader must fall back to the total.
	Blocks    int `json:"blocks"`
	NewBlocks int `json:"new_blocks"`
	TokensEst int `json:"tokens_est"`
	// NewTokensEst is the estimated size of the blocks this request committed
	// (sticky blocks excluded), so the chip can say "this turn folded 8.3k
	// tokens" instead of only how many blocks moved. Rows written before
	// 2026-11-21 carry zero here.
	NewTokensEst  int   `json:"new_tokens_est"`
	Skipped       int   `json:"skipped"`
	ArchiveErrors int   `json:"archive_errors"`
	FoldMS        int64 `json:"fold_ms"`
	// RewriteTokens is what this fold cost: the part of the fold request billed
	// at full price instead of the 0.1x cache read. That is input_tokens plus
	// cache_creation_input_tokens — the second term was missing before
	// 2026-11-20, so rows written earlier under-report and must not be summed
	// with newer ones as if they measured the same thing. It is only known
	// after the response stream ends; -1 means the turn ended without a usage
	// sample (see usage_source, which says so explicitly).
	RewriteTokens int `json:"rewrite_tokens"`
	// UsageInput / UsageCacheCreation / UsageCacheRead are the raw counters the
	// rewrite cost is derived from, kept so the number can be re-derived
	// without re-reading the response stream.
	UsageInput int `json:"usage_input"`
	// UsageOutput is the upstream output_tokens counter. It is what the
	// completion record reports as "this run's output"; without it the run
	// reads as pure input.
	UsageOutput        int `json:"usage_output"`
	UsageCacheCreation int `json:"usage_cache_creation"`
	UsageCacheRead     int `json:"usage_cache_read"`
	// UsageSource is "response" when the counters above came from the upstream
	// usage block and "missing" when the turn ended without one. It replaces
	// inferring "no sample" from a negative rewrite_tokens.
	UsageSource string `json:"usage_source"`
	// UsageMissingReason says why a missing sample is missing (see
	// fold.UsageMissing*). Empty on every row with a sample and on rows written
	// before the field existed, so "unknown" never reads as a diagnosis.
	UsageMissingReason string `json:"usage_missing_reason"`
	// UsageProvenance says whose counters these are: UsageProvenanceUpstream
	// when the request went to the provider's own API, UsageProvenanceRelay when
	// it went through a relay that may synthesize them. Empty means the row
	// predates the field or carried no sample, and the UI must then stay silent
	// instead of guessing.
	UsageProvenance string `json:"usage_provenance"`
	// Phase 1 policy diagnostics. Additive and backward-compatible: old rows
	// decode with zero values, and a missing bool stays false rather than
	// claiming a cache sample was available.
	NewNetSavingsTokens     int    `json:"new_net_savings_tokens"`
	StickyNetSavingsTokens  int    `json:"sticky_net_savings_tokens"`
	PendingNetSavingsTokens int    `json:"pending_net_savings_tokens"`
	PendingCandidates       int    `json:"pending_candidates"`
	PolicyReason            string `json:"policy_reason,omitempty"`
	DelayReason             string `json:"delay_reason,omitempty"`
	EarliestModifiedOffset  int    `json:"earliest_modified_offset"`
	RequestsSinceCommit     int    `json:"requests_since_commit,omitempty"`
	BatchInterval           int    `json:"batch_interval,omitempty"`
	FallbackTargetTokens    int    `json:"fallback_target_tokens,omitempty"`
	WindowTokens            int    `json:"window_tokens,omitempty"`
	WindowEmergencyTokens   int    `json:"window_emergency_tokens,omitempty"`
	// Phase 2 selection and rebuild cost diagnostics. Estimated and observed
	// values are separate: missing samples use -1 plus an explicit source, and
	// old rows have empty sources rather than a misleading zero.
	SelectionStrategy              string `json:"selection_strategy,omitempty"`
	SelectionEvaluations           int    `json:"selection_evaluations,omitempty"`
	SelectionMicros                int64  `json:"selection_micros,omitempty"`
	EstimatedRebuildTokens         int    `json:"estimated_rebuild_tokens"`
	EstimatedRebuildSource         string `json:"estimated_rebuild_source,omitempty"`
	EstimatedRebuildEarliestOffset int    `json:"estimated_rebuild_earliest_offset"`
	EstimatedNetBenefitTokens      int    `json:"estimated_net_benefit_tokens"`
	// FirstForward is the Phase 3 first-forward accounting for this request.
	// Historical Folded*/New*/Estimated* fields above stay untouched; this
	// nested object carries original bytes, first-forward bytes, compacted
	// bytes, archive results, read-back counters and fallback reasons.
	FirstForward          *FirstForwardLedger `json:"first_forward,omitempty"`
	ObservedRebuildTokens int                 `json:"observed_rebuild_tokens"`
	ObservedRebuildSource string              `json:"observed_rebuild_source,omitempty"`
	// Phase 4 separates uncached fresh input from the cache-creation rebuild
	// observed after a rewrite. Missing samples use -1 with an explicit source;
	// old rows have empty sources and are excluded from these two totals.
	NonCachedInputTokens    int    `json:"non_cached_input_tokens"`
	NonCachedInputSource    string `json:"non_cached_input_source,omitempty"`
	AttributedRebuildTokens int    `json:"attributed_rebuild_tokens"`
	AttributedRebuildSource string `json:"attributed_rebuild_source,omitempty"`
	// Cache state before this request's response (from the previous observed
	// response) and after it. The before snapshot is captured at fold time; the
	// after snapshot is this turn's usage. Available=false plus a missing reason
	// means unknown, not zero.
	CacheBeforeAvailable     bool   `json:"cache_before_available"`
	CacheBeforeContextTokens int    `json:"cache_before_context_tokens,omitempty"`
	CacheBeforeCacheCreation int    `json:"cache_before_cache_creation,omitempty"`
	CacheBeforeCacheRead     int    `json:"cache_before_cache_read,omitempty"`
	CacheBeforeMissingReason string `json:"cache_before_missing_reason,omitempty"`
	CacheAfterAvailable      bool   `json:"cache_after_available"`
	CacheAfterContextTokens  int    `json:"cache_after_context_tokens,omitempty"`
	CacheAfterCacheCreation  int    `json:"cache_after_cache_creation,omitempty"`
	CacheAfterCacheRead      int    `json:"cache_after_cache_read,omitempty"`
	CacheAfterMissingReason  string `json:"cache_after_missing_reason,omitempty"`
}

const (
	// UsageSourceResponse marks a ledger row whose counters came from the
	// upstream usage block.
	UsageSourceResponse = "response"
	// UsageSourceMissing marks a ledger row whose turn ended without a usage
	// sample; its rewrite cost is unknown, not zero.
	UsageSourceMissing = "missing"
	// UsageProvenanceUpstream marks counters reported by the provider's own API.
	UsageProvenanceUpstream = "upstream"
	// UsageProvenanceRelay marks counters reported through a relay (llmux and
	// the like), which may be estimates rather than metered usage.
	UsageProvenanceRelay = "relay"
)

// LedgerStore appends one line per folded request under dir.
type LedgerStore struct {
	dir string
	mu  sync.Mutex
}

// NewLedgerStore returns a store writing into dir, or nil when dir is empty so
// callers can treat "no archive directory" as "no ledger".
func NewLedgerStore(dir string) *LedgerStore {
	if dir == "" {
		return nil
	}
	return &LedgerStore{dir: dir}
}

func (l *LedgerStore) path(sessionKey string) string {
	return filepath.Join(l.dir, SessionFileName(sessionKey))
}

// Write appends one line. The caller's request path must not fail because a
// diagnostic aid could not be written, so the error is returned for logging
// rather than propagated into the fold. It never fsyncs.
func (l *LedgerStore) Write(sessionKey string, entry LedgerEntry) error {
	if l == nil || sessionKey == "" {
		return nil
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(l.dir, 0o700)
	path := l.path(sessionKey)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(line); err != nil {
		_ = file.Close()
		return err
	}
	info, statErr := file.Stat()
	_ = file.Close()
	if statErr == nil && info.Size() > ledgerMaxBytes {
		// Rotation is maintenance on the file that was just written; failing it
		// leaves an oversized but readable ledger, so it does not fail the write.
		l.compactLocked(path)
	}
	return nil
}

// compactLocked keeps the tail of an oversized ledger. Called with l.mu held.
func (l *LedgerStore) compactLocked(path string) {
	entries, err := readLedgerFile(path, ledgerKeepLines)
	if err != nil || len(entries) == 0 {
		return
	}
	temp, err := os.CreateTemp(l.dir, ".compact-*")
	if err != nil {
		return
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	writer := bufio.NewWriter(temp)
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			_ = temp.Close()
			return
		}
		if _, err := writer.Write(append(line, '\n')); err != nil {
			_ = temp.Close()
			return
		}
	}
	if err := writer.Flush(); err != nil {
		_ = temp.Close()
		return
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return
	}
	if err := temp.Close(); err != nil {
		return
	}
	_ = os.Rename(tempName, path)
}

// Read returns up to ledgerReadLimit of the most recent entries, oldest first.
// Read errors are folded into "nothing to show": the chip is a diagnostic.
func (l *LedgerStore) Read(sessionKey string) []LedgerEntry {
	entries, err := l.read(sessionKey, ledgerReadLimit)
	if err != nil {
		return nil
	}
	return entries
}

// read returns up to limit of the most recent entries, oldest first. limit <= 0
// means no limit.
func (l *LedgerStore) read(sessionKey string, limit int) ([]LedgerEntry, error) {
	if l == nil || sessionKey == "" {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return readLedgerFile(l.path(sessionKey), limit)
}

func readLedgerFile(path string, limit int) ([]LedgerEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()

	// Only the tail is interesting; a compacted file is a couple of thousand
	// lines, well within one pass.
	entries := make([]LedgerEntry, 0, 64)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry LedgerEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			// A truncated final line is expected after a crash. Skip it rather
			// than failing the whole read.
			continue
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return entries, err
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// ContextSaving is what the read-only API returns: the newest snapshot plus
// aggregate counts over the recent history.
type ContextSaving struct {
	RecentFolds *RecentFolds `json:"recent_folds,omitempty"`
	Latest      LedgerEntry  `json:"latest"`
	// Requests counts folded requests in the retained history.
	Requests int `json:"requests"`
	// MaxSavedBytes is the largest single-request saving seen, which is the
	// number that answers "how much is this worth at peak".
	MaxSavedBytes int `json:"max_saved_bytes"`
	// TotalSavedBytes and TotalSavedTokens are the running totals over the same
	// retained window as Requests: one turn's fold is small, a session's is
	// what the user is actually paying to keep. Bytes are exact; tokens are the
	// kernel's estimate and only cover rows that carry one (SavedTokenSamples).
	TotalSavedBytes  int `json:"total_saved_bytes"`
	TotalSavedTokens int `json:"total_saved_tokens"`
	// SavedTokenSamples counts the rows the token total is made of, so "0 saved"
	// and "nothing measured" stay distinguishable.
	SavedTokenSamples int `json:"saved_token_samples"`
	// TotalRewriteTokens sums the known rewrite samples: what folding paid
	// against what it saved. Unknown samples (-1) are excluded.
	TotalRewriteTokens int `json:"total_rewrite_tokens"`
	// RewriteSamples counts the known samples the total is made of, so "0 paid"
	// and "nothing measured" are distinguishable.
	RewriteSamples int `json:"rewrite_samples"`
	// UsageMissing counts folded turns whose response carried no usage block.
	UsageMissing int `json:"usage_missing"`
	// TotalContextTokens and TotalFoldedTokens are the billing-context view of
	// the same rows: the upstream counters (input + cache creation + cache read)
	// plus the folded content those requests carried. Their ratio is the only
	// saving percentage that is not diluted by non-text body bytes — a Codex
	// body is mostly encrypted reasoning, so req_bytes says 3% while the billed
	// context says 39%. Rows without a usage sample or a token estimate are
	// excluded, and ContextTokenSamples says how many rows the totals cover.
	TotalContextTokens  int `json:"total_context_tokens"`
	TotalFoldedTokens   int `json:"total_folded_tokens"`
	ContextTokenSamples int `json:"context_token_samples"`
	// Phase 1 policy totals: estimated net savings after pointer-card cost,
	// split between newly committed and reused sticky blocks, plus how many
	// rows lacked a usable cache-before or cache-after sample.
	TotalNewNetSavingsTokens    int `json:"total_new_net_savings_tokens"`
	TotalStickyNetSavingsTokens int `json:"total_sticky_net_savings_tokens"`
	CacheBeforeMissing          int `json:"cache_before_missing"`
	CacheAfterMissing           int `json:"cache_after_missing"`
	// Phase 2 totals keep estimated rebuild cost separate from observed
	// rebuild cost; rows with a missing sample (-1) are excluded.
	TotalEstimatedRebuildTokens int `json:"total_estimated_rebuild_tokens"`
	EstimatedRebuildSamples     int `json:"estimated_rebuild_samples"`
	TotalObservedRebuildTokens  int `json:"total_observed_rebuild_tokens"`
	ObservedRebuildSamples      int `json:"observed_rebuild_samples"`
	// Phase 4 denominators, wire-line net savings, and split observed terms.
	TotalUncompactedBytes        int `json:"total_uncompacted_bytes"`
	TotalUncompactedTokens       int `json:"total_uncompacted_tokens"`
	UncompactedTokenSamples      int `json:"uncompacted_token_samples"`
	TotalWireNetSavedBytes       int `json:"total_wire_net_saved_bytes"`
	TotalWireNetSavedTokens      int `json:"total_wire_net_saved_tokens"`
	WireNetTokenSamples          int `json:"wire_net_token_samples"`
	TotalNonCachedInputTokens    int `json:"total_non_cached_input_tokens"`
	NonCachedInputSamples        int `json:"non_cached_input_samples"`
	TotalAttributedRebuildTokens int `json:"total_attributed_rebuild_tokens"`
	AttributedRebuildSamples     int `json:"attributed_rebuild_samples"`
}

// SummarizeLedger folds the retained history into the chip's numbers.
//
// It deliberately does not return the rows: the chip only renders the latest
// snapshot plus these counts, and shipping the retained history (up to
// ledgerReadLimit rows) made the response tens of kilobytes for data no
// caller read.
func SummarizeLedger(entries []LedgerEntry) ContextSaving {
	summary := ContextSaving{}
	if len(entries) == 0 {
		return summary
	}
	summary.RecentFolds = summarizeRecent(entries)
	summary.Latest = entries[len(entries)-1]
	summary.Requests = len(entries)
	for _, entry := range entries {
		if entry.SavedBytes > summary.MaxSavedBytes {
			summary.MaxSavedBytes = entry.SavedBytes
		}
		summary.TotalSavedBytes += entry.SavedBytes
		summary.TotalNewNetSavingsTokens += entry.NewNetSavingsTokens
		summary.TotalStickyNetSavingsTokens += entry.StickyNetSavingsTokens
		if !entry.CacheBeforeAvailable {
			summary.CacheBeforeMissing++
		}
		if !entry.CacheAfterAvailable {
			summary.CacheAfterMissing++
		}
		if entry.EstimatedRebuildSource != "" && entry.EstimatedRebuildTokens >= 0 {
			summary.TotalEstimatedRebuildTokens += entry.EstimatedRebuildTokens
			summary.EstimatedRebuildSamples++
		}
		if entry.ObservedRebuildSource != "" && entry.ObservedRebuildTokens >= 0 {
			summary.TotalObservedRebuildTokens += entry.ObservedRebuildTokens
			summary.ObservedRebuildSamples++
		}
		uncompactedBytes := entry.UncompactedBytes
		if uncompactedBytes == 0 {
			uncompactedBytes = entry.ReqBytes
		}
		uncompactedTokens := entry.UncompactedTokensEst
		if uncompactedTokens == 0 {
			uncompactedTokens = entry.ReqTokensEst
		}
		if uncompactedBytes != 0 {
			summary.TotalUncompactedBytes += uncompactedBytes
		}
		if uncompactedTokens > 0 {
			summary.TotalUncompactedTokens += uncompactedTokens
			summary.UncompactedTokenSamples++
		}
		wireBytes := entry.WireNetSavedBytes
		if wireBytes == 0 && entry.SavedBytes != 0 {
			wireBytes = entry.SavedBytes
		}
		summary.TotalWireNetSavedBytes += wireBytes
		wireTokens := entry.WireNetSavedTokensEst
		if wireTokens == 0 && entry.UncompactedTokensEst == 0 && entry.ReqTokensEst > 0 && entry.ForwardTokensEst > 0 {
			wireTokens = entry.ReqTokensEst - entry.ForwardTokensEst
		}
		if entry.UncompactedTokensEst > 0 || (entry.ReqTokensEst > 0 && entry.ForwardTokensEst > 0) {
			summary.TotalWireNetSavedTokens += wireTokens
			summary.WireNetTokenSamples++
		}
		if entry.NonCachedInputSource != "" && entry.NonCachedInputTokens >= 0 {
			summary.TotalNonCachedInputTokens += entry.NonCachedInputTokens
			summary.NonCachedInputSamples++
		}
		if entry.AttributedRebuildSource != "" && entry.AttributedRebuildTokens >= 0 {
			summary.TotalAttributedRebuildTokens += entry.AttributedRebuildTokens
			summary.AttributedRebuildSamples++
		}
		// A row without the token estimates contributes nothing to the token
		// total rather than an inferred count: bytes/4 is off by ~2x on CJK.
		if entry.ReqTokensEst > 0 && entry.ForwardTokensEst > 0 {
			summary.TotalSavedTokens += entry.ReqTokensEst - entry.ForwardTokensEst
			summary.SavedTokenSamples++
		}
		// Billing-context totals: only rows that reported both a usage sample
		// and the folded-token estimate can contribute. Mixing a measured
		// context with an estimated one would make the percentage meaningless.
		if entry.UsageSource != UsageSourceMissing && entry.TokensEst > 0 {
			contextTokens := entry.UsageInput + entry.UsageCacheCreation + entry.UsageCacheRead
			if contextTokens > 0 {
				summary.TotalContextTokens += contextTokens
				summary.TotalFoldedTokens += entry.TokensEst
				summary.ContextTokenSamples++
			}
		}
		// Legacy rows (written before usage_source existed) have an empty
		// source; they are still counted when their rewrite is known.
		if entry.UsageSource == UsageSourceMissing {
			summary.UsageMissing++
			continue
		}
		if entry.RewriteTokens >= 0 {
			summary.TotalRewriteTokens += entry.RewriteTokens
			summary.RewriteSamples++
		}
	}
	return summary
}
