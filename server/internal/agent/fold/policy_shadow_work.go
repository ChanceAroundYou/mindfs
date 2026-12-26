package fold

type policyShadowWork struct {
	bytes    int
	geometry int
	reason   string
}

// Charge only when estimation actually reaches the distribution pass. Phase
// 1 does not estimate rebuild, and ambiguous non-text and the window ceiling
// return before touching body bytes. Never use a partially evaluated trial.
func (w *policyShadowWork) charge(bodyBytes, intervals int) bool {
	switch {
	case intervals > shadowMaxIntervals:
		w.reason = "interval_limit"
	case bodyBytes > shadowMaxWorkBytes-w.bytes:
		w.reason = "estimated_work_limit"
	case intervals*intervals > shadowMaxGeometryWork-w.geometry:
		w.reason = "interval_work_limit"
	default:
		w.bytes += bodyBytes
		w.geometry += intervals * intervals
		return true
	}
	return false
}

// Only the shadow profile shares a shape, scoped to one frozen request.
// After validating spans, each suffix can reuse the same interval weights.
type policyShadowProfileShape struct {
	weighted             []rebuildInterval
	totalWeight          int
	hasNonText           bool
	nonTextEnd           int
	invalidBeforeNonText bool
}

// Preserve the baseline's first error while finding the last unknown boundary
// once. The complete geometry is still checked before using either bound.
func scanPolicyShadowProfile(bodyLen int, blocks []Block) policyShadowProfileShape {
	var shape policyShadowProfileShape
	for _, block := range blocks {
		if !shape.hasNonText && !validProfileSpan(block.Span, bodyLen) {
			shape.invalidBeforeNonText = true
		}
		if block.NonText {
			shape.hasNonText = true
			shape.nonTextEnd = max(shape.nonTextEnd, block.Span.End)
		}
	}
	return shape
}
