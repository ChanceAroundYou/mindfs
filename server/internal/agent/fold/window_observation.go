package fold

import "sync/atomic"

const WindowSourceSession = WindowSourceContext

// Harness fallback capacities used when no measurement or explicit
// configuration exists. They are keyed by harness, never by model name.
const (
	ClaudeCodeFallbackWindow = 200000
	CodexFallbackWindow      = 258400
)

var windowGeneration atomic.Uint64

// NextWindowGeneration returns a process-wide monotonic generation for window
// observations. A replacement session can therefore reject a late callback
// from the session record it replaced.
func NextWindowGeneration() uint64 { return windowGeneration.Add(1) }

// CurrentWindowGeneration returns the highest issued generation. New session
// records use it as a floor until their first fresh observation arrives.
func CurrentWindowGeneration() uint64 { return windowGeneration.Load() }

// WindowObservation is one harness-reported window observation. UsageTokens
// is kept separate from WindowTokens so a missing window cannot erase valid
// usage and a usage sample cannot become a capacity measurement.
type WindowObservation struct {
	WindowTokens int
	UsageTokens  int
	Source       string
	Generation   uint64
	ContextEpoch uint64
	OwnerKey     string
	SessionID    string
	ThreadID     string
	Reset        bool
}

// WindowState is the value retained for one session.
type WindowState struct {
	Tokens       int
	Source       string
	Generation   uint64
	ContextEpoch uint64
}

// ValidWindowTokens rejects missing or negative capacities without imposing a
// model-specific ceiling: 475k and other real windows must pass unchanged.
func ValidWindowTokens(tokens int) bool { return tokens > 0 }

// MergeWindowObservation applies one observation to a session's retained
// value. A stale generation, an older context epoch, or another owner is
// rejected. An explicit reset clears only the window state, never usage.
func MergeWindowObservation(current WindowState, next WindowObservation, ownerKey string) (WindowState, bool) {
	if next.OwnerKey != "" && ownerKey != "" && next.OwnerKey != ownerKey {
		return current, false
	}
	if next.Generation == 0 || (current.Generation > 0 && next.Generation <= current.Generation) {
		return current, false
	}
	if next.Reset {
		if current.Generation > 0 && next.ContextEpoch < current.ContextEpoch {
			return current, false
		}
		return WindowState{Source: WindowSourceUnknown, Generation: next.Generation, ContextEpoch: next.ContextEpoch}, true
	}
	if current.Generation > 0 && next.ContextEpoch < current.ContextEpoch {
		return current, false
	}
	if !ValidWindowTokens(next.WindowTokens) {
		return current, false
	}
	source := next.Source
	if source == "" {
		source = WindowSourceObserved
	}
	return WindowState{
		Tokens:       next.WindowTokens,
		Source:       source,
		Generation:   next.Generation,
		ContextEpoch: next.ContextEpoch,
	}, true
}

// MergeWindowObservationAtEpoch applies one observation in an explicit
// context generation. Context generations are independent of transport turn
// generations: a new turn with the same context can update the window, while
// any late observation from an older context epoch is rejected even when its
// event sequence is newer.
func MergeWindowObservationAtEpoch(current WindowState, next WindowObservation, ownerKey string, contextEpoch uint64) (WindowState, bool) {
	if next.ContextEpoch != 0 && next.ContextEpoch < contextEpoch {
		return current, false
	}
	return MergeWindowObservation(current, next, ownerKey)
}

// FallbackWindowForHarness returns the documented per-harness fallback. The
// empty harness keeps the legacy unknown-window behavior.
func FallbackWindowForHarness(harness string) int {
	switch harness {
	case "claude":
		return ClaudeCodeFallbackWindow
	case "codex":
		return CodexFallbackWindow
	default:
		return 0
	}
}

// ResolveRequestWindow applies the required precedence: this request's fresh
// observation, a still-valid same-session value, explicit configuration, then
// the harness fallback. Non-positive values are unknown, never fabricated.
func ResolveRequestWindow(observed, session, configured, fallback int) WindowResolution {
	if ValidWindowTokens(observed) {
		return WindowResolution{Tokens: observed, Source: WindowSourceObserved}
	}
	if ValidWindowTokens(session) {
		return WindowResolution{Tokens: session, Source: WindowSourceSession}
	}
	if ValidWindowTokens(configured) {
		return WindowResolution{Tokens: configured, Source: WindowSourceConfig}
	}
	if ValidWindowTokens(fallback) {
		return WindowResolution{Tokens: fallback, Source: WindowSourceFallback}
	}
	return WindowResolution{Source: WindowSourceUnknown}
}
