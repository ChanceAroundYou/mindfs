package fold

import "time"

// Adapter is one harness's wire protocol, as the engine needs it.
//
// The engine owns every policy decision; an adapter only parses, decodes,
// encodes, and splices. That split is what lets one implementation serve
// Anthropic Messages, OpenAI Responses, and anything else that resends its
// history: the policy sees rounds and results, never a request schema.
type Adapter interface {
	// Name identifies the adapter in logs and in the engine map.
	Name() string
	// Scan parses a request body into rounds in wire order. An unknown or
	// malformed structure must return an error: the engine forwards the
	// original body rather than guess.
	Scan(body []byte) (*Conversation, error)
	// Text decodes one result's text. The engine calls it only for a candidate
	// it is about to render, so an adapter must not decode during Scan.
	Text(body []byte, r Result) (string, bool)
	// Encode renders pointer text as the exact literal Splice will write for
	// that span. The engine measures savings on these bytes rather than on the
	// decoded text, because escaping can turn a fold into an expansion.
	Encode(text string) string
	// Splice writes each replacement's literal into its span and copies every
	// other byte verbatim. An empty replacement list must return the body
	// unchanged.
	Splice(body []byte, reps []Replacement) ([]byte, error)
	// Usage extracts and normalizes a response's token accounting. The second
	// return is false when the response carries no usage block.
	Usage(resp []byte) (Usage, bool)
	// Guard decides whether a model may be rewritten by a proxy at all.
	Guard(model string, cfg Config) GuardVerdict
	// Window returns the model's context window, or 0 when unknown; the
	// engine then falls back to the configured value.
	Window(model string) int
}

// Session is the per-session state the engine reads and updates.
//
// The caller owns the lock: it fills Request.Session from its own state under
// whatever mutex protects it, calls Fold without holding it, and writes back
// the fields the engine changed.
type Session struct {
	Prefixes      PrefixHistory
	DeferOrdinary bool
	Commits       *Commits
	// PendingColdFold is the CLI-compacted signal. It is spent only when the
	// request actually had candidates, because the request right after a
	// compaction often has nothing foldable.
	PendingColdFold bool
	// CompactedAt is when that signal arrived. A signal older than the cache
	// TTL is dropped: by then the cache is cold anyway and the idle rule covers
	// it.
	CompactedAt  time.Time
	LastUsageAt  time.Time
	NoReadStreak int
	LastContext  int
	// LastCacheRead and LastCacheCreation are the cache counters observed on
	// the previous response. Phase 2 uses them, together with LastContext, to
	// estimate how much cached prefix a rewrite would rebuild. Zero means no
	// reliable cache sample and the policy falls back to Phase 1.
	LastCacheRead     int
	LastCacheCreation int
	// PrefixWarned records that the "unknown model, allowing rewrite" warning
	// was already logged for this session.
	// CacheUnknown is true when the last response carried no usage sample, so
	// the conservative policy must not use idle/no-read rules. Explicit
	// PostCompact cold opportunities still apply.
	CacheUnknown bool
	// CacheState carries the observed evidence separately from the legacy guard.
	CacheState string
	// ContextEpoch identifies the compaction/context generation. Batch state is
	// reset whenever the epoch changes.
	ContextEpoch int
	// Generation identifies the proxy-side session record that produced this
	// snapshot. A stale snapshot whose session was unregistered and replaced
	// must not write its decision back into the new record.
	Generation uint64
	// Batch holds the hot-cache accumulation state. The caller may share the
	// pointer across requests; the engine mutates it in place.
	Batch *BatchState
	// FirstForward holds the Phase 3 per-session record of blocks compacted on
	// first forward (and those kept verbatim). It is separate from Commits,
	// which belongs to historical folding; the engine mutates it in place.
	FirstForward *FirstForwardState
	// PrefixWarned is written back by the engine after warning once.
	PrefixWarned bool
}

// Request is one request as the engine sees it.
type Request struct {
	HistoryProbe *HistoryProbe
	Body         []byte
	Session      *Session
	// Now is the clock; the engine reads it once so one decision is consistent.
	Now time.Time
	// FoldAllowed is the caller's session-level gate (for example an isolated
	// ConfigDir session, which must never be rewritten).
	FoldAllowed bool
	// LastEstimate is the previous request's pre-fold estimate, used to bound
	// this request's growth. Zero means "no previous sample".
	LastEstimate int
	// LastActual and LastForwardEst are the previous request's calibration
	// pair: the upstream-reported context size and the estimate the proxy
	// forwarded. Zero means "not measured yet".
	LastActual     int
	LastForwardEst int
	// Preview rehearses the policy instead of applying it: the engine plans,
	// reports the decision and the savings a fold would produce, and records the
	// keys it would commit — so a later rehearsal sees the same monotone
	// boundary mode=on would have — but never renders a pointer, writes an
	// archive, or changes the body. Shadow mode uses it to measure a live node
	// before folding is turned on.
	//
	// Preview implies fold planning even when FoldAllowed is false: the caller
	// says "tell me what you would do", not "do it".
	Preview bool
	// ObservePolicyShadows reports pure, bounded alternatives to the current
	// main-request decision without applying them, even in Preview mode.
	ObservePolicyShadows bool
	// WindowTokens is the context window reported by the client or transport
	// for this request. Zero means unknown.
	WindowTokens int
	// ContextWindowTokens is the last valid window in this session generation.
	ContextWindowTokens int
	// ContextID identifies the transport-level conversation when one token
	// carries several conversations (Antigravity chat). It is echoed into the
	// read-back URL so the endpoint can scope ownership to this conversation.
	ContextID string
}
