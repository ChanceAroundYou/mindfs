package proxy

import "mindfs/server/internal/agent/fold"

// A short, request-counted backoff only affects the ordinary economic lane.
// This is an observed regression signal, not billing or a lifetime forecast.
const feedbackPause = 10

type foldEconomics struct {
	historyID              uint64
	enabled, mixed         bool
	stamp                  fold.PrefixStamp
	ordinaryNet, stickyNet int
}

type foldFeedback struct {
	expectedID                         uint64
	generation, seq                    uint64
	epoch                              int
	prefixes                           fold.PrefixHistory
	previousUncached, previousRead     int
	pendingNet, expectedSticky, excess int
	losses, pause                      int
}

func (h *foldFeedback) deferOrdinary() bool { return h.pause > 0 }

// Called only after the proxy has checked owner, generation, epoch and sequence.
// Fold costs include genuine prompt growth, so require two separate adverse
// batches and verify that each was actually reused on the following request.
// Give credit for both the new fold and one reuse; avoid assuming a price.
func (h *foldFeedback) observe(req *cacheSampleRequest, context, read int) {
	e := req.economics
	// commitCacheSample already checked presence. A measured zero on a
	// new ordinary fold can be the strongest cache break. Never treat it
	// as a hot prefix or as the baseline for the next fold.
	if !e.enabled || context <= 0 || read < 0 || read > context || req.seq == 0 ||
		(read == 0 && e.ordinaryNet == 0 && !e.mixed) {
		*h = foldFeedback{}
		return
	}
	adjacent := h.seq != 0 && req.seq == h.seq+1 && req.epoch == h.epoch && req.generation == h.generation
	if !adjacent {
		*h = foldFeedback{}
	}
	h.generation, h.seq, h.epoch = req.generation, req.seq, req.epoch
	if h.pause > 0 {
		h.pause--
	}
	h.prefixes.Observe(e.stamp, read)
	if e.mixed {
		// A valid first-forward or emergency response advances the pause
		// and can certify a prefix, but cannot establish an ordinary cost.
		h.pendingNet, h.losses, h.previousRead = 0, 0, 0
		return
	}
	fresh := context - read
	if h.pendingNet > 0 {
		if e.ordinaryNet == 0 && e.stickyNet == h.expectedSticky &&
			h.expectedID != 0 && e.historyID == h.expectedID && h.excess > 2*h.pendingNet {
			h.losses++
			if h.losses >= 2 {
				h.pause = feedbackPause
				h.losses = 0
			}
		} else {
			h.losses = 0
		}
		h.pendingNet = 0
	}
	if e.ordinaryNet > 0 && adjacent && h.previousRead > 0 {
		h.pendingNet = e.ordinaryNet
		h.expectedID = e.historyID
		h.expectedSticky = e.stickyNet + e.ordinaryNet
		// Prompt growth alone can increase fresh input, and a smaller
		// request alone can lower reads. Require both signals together.
		h.excess = min(fresh-h.previousUncached, h.previousRead-read)
	}
	h.previousUncached, h.previousRead = fresh, read
}

func economicsFor(out fold.Outcome) foldEconomics {
	if out.ArchiveFailures > 0 || (out.FirstForward != nil && out.FirstForward.ArchiveFailures > 0) {
		return foldEconomics{}
	}
	mixed := (out.FirstForward != nil && out.FirstForward.NewBlocks > 0) ||
		(out.NewBlocks > 0 && out.PolicyReason != fold.PolicyNetSavings)
	return foldEconomics{enabled: true, mixed: mixed, historyID: out.HistoryID, stamp: out.Prefix, ordinaryNet: out.NewNetTokens, stickyNet: out.StickyNetTokens}
}

// Never borrow a prefix across reset, reconnect, unobserved use or an in-flight
// request. All snapshots are copied by value while holding Server.mu.
func (l *liveCompactState) attachFeedback(snapshot *fold.Session) {
	h := &l.feedback
	if !snapshot.CacheUnknown && snapshot.CacheState == fold.CacheHot && h.seq != 0 &&
		h.seq == l.lastCacheSampleSeq && h.seq == l.cacheSampleAppliedSeq &&
		h.generation == snapshot.Generation && h.epoch == snapshot.ContextEpoch {
		snapshot.Prefixes = h.prefixes
		snapshot.DeferOrdinary = h.deferOrdinary()
	}
}
