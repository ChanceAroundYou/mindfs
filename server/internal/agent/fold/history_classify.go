package fold

func (p *HistoryProbe) classifyFormat(body []byte, c *Conversation, f formatResult) {
	p.CapacityMatch = ""
	p.formatCandidate = false
	p.HistoryDetail = "unsupported"
	if p.Reason == "ok" {
		p.CapacityMatch = "strict"
	}
	if p.Reason == "no_baseline" {
		p.HistoryDetail = "no_baseline"
		return
	}
	if !f.valid || !p.Base.formatRaw.valid || !p.Base.formatWire.valid {
		p.HistoryDetail = "ambiguous"
		return
	}
	base := p.Base.formatRaw
	switch {
	case f.stamp.system != base.system:
		p.HistoryDetail = "system_changed"
		return
	case f.stamp.tools != base.tools:
		p.HistoryDetail = "tools_changed"
		return
	case f.stamp.params != base.params || f.stamp.envelope != base.envelope:
		p.HistoryDetail = "parameters_changed"
		return
	case f.stamp.count < base.count:
		p.HistoryDetail = "shorter"
		return
	case f.prefix != base.prefix:
		p.HistoryDetail = "prefix_changed"
		return
	}
	for _, block := range c.Blocks {
		if block.NonText && block.Span.End > f.cut {
			p.HistoryDetail = "opaque_tail"
			return
		}
	}
	if f.stamp.count == base.count {
		p.HistoryDetail = "identical"
	} else {
		p.HistoryDetail = "append"
	}
	if p.Reason == "ok" {
		p.CapacityMatch = "strict"
		return
	}
	if p.Reason == "representation_changed" {
		p.HistoryDetail = "representation_changed"
		return
	}
	if p.Reason != "history_changed" {
		return
	}
	p.formatCandidate = true
	p.Tail = EstimateByteTokens(body[f.cut:c.HistoryEnd])
	// A previously rewritten prefix must be confirmed by verified after replay;
	// scan alone can establish continuity only for an unchanged representation.
	if p.Base.formatRaw != p.Base.formatWire {
		p.HistoryDetail = "representation_changed"
		return
	}
	p.HistoryDetail = "format_only"
	p.CapacityMatch = "whitespace"
}
