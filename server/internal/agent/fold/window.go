package fold

// Window sources. Observed means the harness reported the window for this
// request; Context is a still-valid value observed on this session's current
// context generation; Config is the explicit node or harness override;
// Adapter is the wire adapter's default table; Fallback is the harness default.
const (
	WindowSourceObserved = "observed"
	WindowSourceContext  = "context"
	WindowSourceConfig   = "config"
	WindowSourceAdapter  = "adapter"
	WindowSourceFallback = "fallback"
	WindowSourceUnknown  = "unknown"
)

// WindowResolution pairs a resolved window with the source that supplied it.
// Tokens=0 plus Unknown means no value was known.
type WindowResolution struct {
	Tokens int
	Source string
}

// ResolveWindow takes only a validated same-generation context sample.
// The two primary harnesses have fixed defaults, independent of model names.
func (e *Engine) ResolveWindow(req Request, model string) WindowResolution {
	fallback := 0
	if e.adapter != nil {
		switch e.policy {
		case CodexPolicy:
			fallback = CodexFallbackWindow
		case ClaudePolicy:
			fallback = ClaudeCodeFallbackWindow
		}
	}
	got := ResolveRequestWindow(req.WindowTokens, req.ContextWindowTokens, e.cfg.WindowTokens, fallback)
	if got.Tokens > 0 {
		return got
	}
	if e.adapter != nil && e.policy == adapterPolicy {
		if window := e.adapter.Window(model); window > 0 {
			return WindowResolution{Tokens: window, Source: WindowSourceAdapter}
		}
	}
	return WindowResolution{Source: WindowSourceUnknown}
}
