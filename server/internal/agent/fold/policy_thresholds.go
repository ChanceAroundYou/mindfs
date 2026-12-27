package fold

type HostPolicy string

const (
	adapterPolicy HostPolicy = "adapter"
	GenericPolicy HostPolicy = ""
	ClaudePolicy  HostPolicy = "anthropic"
	CodexPolicy   HostPolicy = "responses"
)

// PressureLine exposes the same pre-hysteresis boundary to offline diagnostics.
func (e *Engine) PressureLine(window int) int {
	if p := policyForWindow(string(e.policy), window); p.pressure > 0 {
		return p.pressure
	}
	return pressureThreshold(PolicyInput{Window: window})
}

// Values are tied to the host policy, never to a model name or inferred
// from the window. Keep the same proportions on a measured larger window.
type windowPolicy struct {
	rail, cold, pressure int
	// Twice the multiplier so a half-token advantage remains strictly positive.
	weight int
}

func policyForWindow(name string, window int) windowPolicy {
	var p windowPolicy
	var base int
	switch name {
	case "anthropic":
		base, p = ClaudeCodeFallbackWindow, windowPolicy{70000, 50000, 150000, 4}
	case "responses":
		base, p = CodexFallbackWindow, windowPolicy{80000, 60000, 230000, 1}
	default:
		return p
	}
	if window <= 0 {
		window = base
	}
	scale := func(v int) int { return max(1, window/base*v+window%base*v/base) }
	p.rail, p.cold, p.pressure = scale(p.rail), scale(p.cold), scale(p.pressure)
	return p
}

// Keep the shared engine immutable. The cold evidence check and both planners
// must see the same request-specific rails.
func (e *Engine) withWindow(window int) *Engine {
	p := policyForWindow(string(e.policy), window)
	if p.weight == 0 {
		return e
	}
	local := *e
	local.cfg.windowPolicy = p
	if e.cfg.defaultRail && e.cfg.RailTokens == 100000 {
		local.cfg.RailTokens = p.rail
	}
	if e.cfg.defaultColdRail && e.cfg.ColdRailTokens == 60000 {
		local.cfg.ColdRailTokens = p.cold
	}
	return &local
}

func (b Budget) score(net, rebuild int) int {
	weight := b.rebuildWeight
	if weight == 0 {
		weight = 2
	}
	return 2*net - weight*rebuild
}

// Report whole tokens, rounding a positive fractional gain up. The selector
// ranks and checks the sign at full half-token precision.
func wholeBenefit(score int) int {
	if score > 0 {
		return (score + 1) / 2
	}
	return (score - 1) / 2
}
