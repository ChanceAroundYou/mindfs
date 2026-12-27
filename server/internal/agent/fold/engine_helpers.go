package fold

import (
	"fmt"
	"time"
)

// abandon resets the counters of a fold that will not be forwarded and hands
// back the original body. Commits already adopted in pass 1 stay adopted; they
// cost one render next request and never change the body.
func (e *Engine) abandon(out *Outcome, body []byte, reason string) Outcome {
	out.Body = body
	out.Folded = false
	out.FirstForward = nil
	out.Skipped += out.FoldedBlocks
	out.FoldedBlocks, out.FoldedTokens, out.FoldedBytes = 0, 0, 0
	out.StickyBlocks, out.NewBlocks = 0, 0
	out.StickyNetTokens, out.NewNetTokens = 0, 0
	out.EarliestModified = -1
	out.NewEarliestModified = -1
	out.Verdict = Verdict{Block: true, Reason: reason}
	return *out
}

// coldDecision assembles the session's cold signals and applies the rule. It
// drops a PostCompact flag older than the cache TTL in the same call that reads
// it, so a stale flag cannot make a later request look cold.
func (e *Engine) coldDecision(req Request) (bool, string) {
	snapshot := ColdSnapshot{
		PendingCompact: req.Session.PendingColdFold,
		CompactedAt:    req.Session.CompactedAt,
		LastUsageAt:    req.Session.LastUsageAt,
		NoReadStreak:   req.Session.NoReadStreak,
		LastContext:    req.Session.LastContext,
		CacheUnknown:   req.Session.CacheUnknown,
	}
	if e.cfg.windowPolicy.weight != 0 && req.Session.CacheState != CacheHot && req.Session.CacheState != CacheCold {
		// An ambiguous sample cannot turn into confirmed cold just by aging.
		// An explicit compaction signal still takes precedence.
		snapshot.CacheUnknown = true
	}
	if snapshot.PendingCompact {
		ttl := time.Duration(e.cfg.CacheTTLSeconds) * time.Second
		if !snapshot.CompactedAt.IsZero() && req.Now.Sub(snapshot.CompactedAt) >= ttl {
			req.Session.PendingColdFold = false
			snapshot.PendingCompact = false
		}
	}
	return ColdDecision(snapshot, e.cfg, req.Now)
}

// checkSpliceBounds rejects a replacement set that is out of order, out of
// range, or would more than double the body. A rewrite that grows the request
// by its own size is a bug, not a fold.
func checkSpliceBounds(bodyLen int, reps []Replacement) error {
	delta := 0
	cursor := 0
	for _, rep := range reps {
		if rep.Span.Start < cursor || rep.Span.End > bodyLen || rep.Span.Start >= rep.Span.End {
			return fmt.Errorf("%w: replacement span out of order or range", ErrVerifyFailed)
		}
		delta += len(rep.Literal) - (rep.Span.End - rep.Span.Start)
		cursor = rep.Span.End
	}
	if delta >= 0 && delta > bodyLen {
		return fmt.Errorf("%w: rewrite more than doubles the body", ErrVerifyFailed)
	}
	return nil
}

// verifyConversation asserts the invariants a fold must never break (I1/I2):
// the same rounds in the same order, each with the same calls and the same
// number of results, and no result changing its text shape or failure flag.
func verifyConversation(before *Conversation, folded []byte, adapter Adapter, out *Outcome) error {
	after, err := adapter.Scan(folded)
	if err != nil {
		return fmt.Errorf("%w: rewritten body does not scan", ErrVerifyFailed)
	}
	out.ForwardEstimate = after.Estimated
	if len(before.Rounds) != len(after.Rounds) {
		return fmt.Errorf("%w: round count changed", ErrVerifyFailed)
	}
	for index := range before.Rounds {
		oldRound := before.Rounds[index]
		newRound := after.Rounds[index]
		if len(oldRound.Results) != len(newRound.Results) {
			return fmt.Errorf("%w: result count changed in round %d", ErrVerifyFailed, index)
		}
		for resultIndex := range oldRound.Results {
			oldResult := oldRound.Results[resultIndex]
			newResult := newRound.Results[resultIndex]
			if oldResult.CallID != newResult.CallID {
				return fmt.Errorf("%w: call pairing changed", ErrVerifyFailed)
			}
			if oldResult.Failed != newResult.Failed || oldResult.NonText != newResult.NonText {
				return fmt.Errorf("%w: result shape changed", ErrVerifyFailed)
			}
		}
	}
	return nil
}
