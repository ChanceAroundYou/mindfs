package fold

import (
	"hash/maphash"
	"sort"
)

// HistoryPoint has no wire data. Both hashes include the envelope before
// the array and its footer. Keep raw offsets even after a variable-size splice.
type HistoryPoint struct {
	raw, wire             PrefixStamp
	opaque                bool
	formatRaw, formatWire formatStamp
}

type HistoryProbe struct {
	DisableFormat                bool
	Base, Current                HistoryPoint
	Reason                       string
	HistoryDetail, CapacityMatch string
	formatCandidate              bool
	Tail, Fresh, Affected        int
}

func (p *HistoryProbe) scan(body []byte, c *Conversation) {
	if p == nil {
		return
	}
	p.Reason = "unsupported"
	p.HistoryDetail = ""
	if !p.DisableFormat {
		p.HistoryDetail = "unsupported"
	}
	p.CapacityMatch = ""
	p.Current = HistoryPoint{}
	p.formatCandidate = false
	if c.Refuse != "" || c.HistoryEnd <= 0 || c.HistoryEnd >= len(body) || body[c.HistoryEnd] != ']' {
		return
	}
	end := c.HistoryEnd
	raw := PrefixStamp{end: end, history: maphash.Bytes(prefixSeed, body[:end]), footer: maphash.Bytes(prefixSeed, body[end:])}
	p.Current = HistoryPoint{raw: raw, wire: raw}
	p.Affected = -1
	var format formatResult
	if !p.DisableFormat {
		format = formatHistory(body, end, p.Base.formatRaw.count)
		p.Current.formatRaw, p.Current.formatWire = format.stamp, format.stamp
	}
	prev := p.Base.raw
	opaqueTail := false
	for _, block := range c.Blocks {
		if block.NonText {
			p.Current.opaque = true
			if block.Span.End > prev.end {
				opaqueTail = true
			}
		}
	}
	switch {
	case prev.end <= 0:
		p.Reason = "no_baseline"
	case prev.end > end || prev.footer != raw.footer || (prev.end < end && body[prev.end] != ',') || maphash.Bytes(prefixSeed, body[:prev.end]) != prev.history:
		p.Reason = "history_changed"
	case opaqueTail:
		p.Reason = "opaque_tail"
	case p.Base.wire != prev:
		p.Reason = "representation_changed"
	default:
		p.Reason = "ok"
	}
	if p.Reason == "ok" || p.Reason == "representation_changed" {
		p.Tail = EstimateByteTokens(body[prev.end:end])
		p.Fresh = p.Tail
	}
	if !p.DisableFormat {
		p.classifyFormat(body, c, format)
	}
}

// Called only after structural verification. Validate the prior representation
// with existing replacements alone. A new historical splice may invalidate it
// on the wire, so estimate the affected part separately for the cost report.
func (p *HistoryProbe) verified(body, wire []byte, sticky, first []Replacement, all []Replacement, newAt int) {
	if p == nil || p.Current.raw.end <= 0 {
		return
	}
	end := p.Current.raw.end
	wireEnd := end + len(wire) - len(body)
	if wireEnd <= 0 || wireEnd >= len(wire) || wire[wireEnd] != ']' {
		p.Current = HistoryPoint{}
		p.Reason = "unsupported"
		p.HistoryDetail = ""
		if !p.DisableFormat {
			p.HistoryDetail = "unsupported"
		}
		p.CapacityMatch = ""
		return
	}
	p.Current.wire = PrefixStamp{end: end, history: maphash.Bytes(prefixSeed, wire[:wireEnd]), footer: maphash.Bytes(prefixSeed, wire[wireEnd:])}
	if !p.DisableFormat {
		wf := formatHistory(wire, wireEnd, p.Base.formatWire.count)
		p.Current.formatWire = wf.stamp
		if p.formatCandidate {
			if wf.valid && wf.prefix == p.Base.formatWire.prefix && wf.stamp.envelope == p.Base.formatWire.envelope {
				p.CapacityMatch = "whitespace"
				p.HistoryDetail = "format_only"
			} else {
				p.CapacityMatch = ""
				p.HistoryDetail = "representation_changed"
			}
		}
	}
	if p.Reason != "ok" && p.Reason != "representation_changed" {
		return
	}
	cut := p.Base.raw.end
	old := append(append([]Replacement(nil), sticky...), first...)
	sort.Slice(old, func(i, j int) bool { return old[i].Span.Start < old[j].Span.Start })
	h := PrefixHistory{n: 1}
	h.samples[0].PrefixStamp = p.Base.wire
	_, matches := matchPrefixes(body, end, old, &h)
	if len(matches) != 1 {
		p.Reason = "representation_changed"
		p.CapacityMatch = ""
		if !p.DisableFormat {
			p.HistoryDetail = "representation_changed"
		}
		return
	}
	p.Reason = "ok"
	// The existing strict decision checks the replay before new splices. The
	// shadow capacity match also requires the bytes actually sent to match.
	if !p.DisableFormat {
		_, sentMatches := matchPrefixes(body, end, all, &h)
		if len(sentMatches) == 1 {
			p.CapacityMatch = "strict"
		} else {
			p.CapacityMatch = ""
			p.HistoryDetail = "representation_changed"
		}
	}
	wireCut, wireNew := cut, newAt
	for _, r := range all {
		if r.Span.End <= cut {
			wireCut += len(r.Literal) - (r.Span.End - r.Span.Start)
		}
		if r.Span.End <= newAt {
			wireNew += len(r.Literal) - (r.Span.End - r.Span.Start)
		}
	}
	if wireCut < 0 || wireCut > wireEnd {
		p.Reason = "unsupported"
		return
	}
	p.Fresh = EstimateByteTokens(wire[wireCut:wireEnd])
	if newAt >= 0 && wireNew >= 0 && wireNew < wireCut && !p.Current.opaque {
		p.Affected = EstimateByteTokens(wire[wireNew:wireCut])
	}
}

func (p HistoryPoint) Valid() bool { return p.raw.end > 0 }
