package proxy

import (
	"sync"
	"sync/atomic"

	"mindfs/server/internal/agent/fold"
)

var sessionGeneration atomic.Uint64

func nextSessionGeneration() uint64 { return sessionGeneration.Add(1) }

func newSessionState(harness, realBaseURL, sessionKey string, foldAllowed bool) *sessionState {
	return &sessionState{
		generation:  nextSessionGeneration(),
		harness:     harness,
		realBaseURL: realBaseURL,
		sessionKey:  sessionKey,
		foldAllowed: foldAllowed,
		live:        liveCompactState{cacheUnknown: true},
	}
}

type sessionState struct {
	agyNative                   bool
	agyConversationRevision     uint64        // guarded by Server.mu
	transport                   *sessionState // parent of a shared-process conversation
	routeBucket, windowRevision uint64
	projection                  projectionBase
	// foldMu serialises folding decisions, batch-state mutation and commit
	// bookkeeping for this session only. It is never held across an upstream
	// request and never shared with another session.
	foldMu sync.Mutex
	// readMu serialises read-back progress against firstForward initialisation.
	readMu sync.Mutex
	// generation is unique per registered sessionState; a fold snapshot from
	// an older generation must not write back into a replacement record.
	generation uint64
	// harness is the agent runtime this session belongs to. It selects the
	// config override, the archive and the ledger. Empty means the default
	// harness (Claude Code).
	harness     string
	realBaseURL string // e.g. "https://openwrt.xiaokubao.space/llmux/v1"
	compactions int    // PostCompact signals seen (observability only)
	requests    int    // proxied requests (first one is logged as evidence)
	sessionKey  string // MindFS session key, for the live-compact ledger
	turnArchive *fold.TurnArchive
	foldAllowed bool // false for isolated-ConfigDir (Router/workflow) sessions
	live        liveCompactState
	// window is the last harness-measured context capacity for this session.
	// It is kept separate from live.lastContext (token usage): a missing window
	// must never erase a usage sample, and a usage sample never becomes a window.
	window fold.WindowState
	// lastEstimate is the previous messages request's pre-fold size estimate,
	// used for the rail projection (design §12.6).
	lastEstimate int
	// lastActual and lastForwardEst are the calibration pair for the rail: the
	// upstream-reported context size of the previous request and the proxy's
	// estimate for the body it forwarded. Together they let the rail compare
	// against real tokens instead of byte estimates (see foldContext.actualScale).
	// Both halves are committed together when the response sample arrives, so
	// they always describe the same request.
	lastActual     int
	lastForwardEst int
	// pendingForwardEst is the estimator size of the request most recently
	// forwarded. It only becomes half of the calibration pair when that same
	// request's usage sample is accepted (see noteActualContext): dropping it
	// there keeps a request that never reports usage from pairing its estimate
	// with an earlier request's actual.
	pendingForwardEst int
	// calibrationReset marks the next accepted sample as a legitimate step
	// change, so the auxiliary-request guard does not reject it. Set by the
	// harness compaction signals: the request that follows a compaction really
	// is a fraction of the previous context.
	calibrationReset bool
	// commits is the set of blocks this session has committed to folding. It is
	// never evicted: losing it would unfold the whole prefix.
	commits *foldCommits
	// firstForward is the Phase 3 per-session compaction record (separate from
	// historical commits) and firstForwardReads its persisted read-back stats.
	firstForward      *fold.FirstForwardState
	firstForwardReads fold.FirstForwardReadStats
}
