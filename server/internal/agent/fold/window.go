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
	if req.WindowTokens > 0 {
		return WindowResolution{Tokens: req.WindowTokens, Source: WindowSourceObserved}
	}
	if req.ContextWindowTokens > 0 {
		return WindowResolution{Tokens: req.ContextWindowTokens, Source: WindowSourceContext}
	}
	if e.cfg.WindowTokens > 0 {
		return WindowResolution{Tokens: e.cfg.WindowTokens, Source: WindowSourceConfig}
	}
	if e.adapter != nil {
		switch e.adapter.Name() {
		case "responses":
			return WindowResolution{Tokens: 258400, Source: WindowSourceFallback}
		case "anthropic":
			return WindowResolution{Tokens: 200000, Source: WindowSourceFallback}
		}
		if window := e.adapter.Window(model); window > 0 {
			return WindowResolution{Tokens: window, Source: WindowSourceAdapter}
		}
	}
	return WindowResolution{Source: WindowSourceUnknown}
}
