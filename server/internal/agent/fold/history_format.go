package fold

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
)

// formatStamp contains only keyed, process-local digests and an item count.
type formatStamp struct {
	prefix, envelope, system, tools, params [2]uint64
	count                                   int
	valid                                   bool
}
type formatResult struct {
	stamp  formatStamp
	prefix [2]uint64
	cut    int
	valid  bool
}

type formatParser struct {
	b           []byte
	i           int
	bad         bool
	historyHash *formatHash
	segment     int
}

func (p *formatParser) space() {
	start := p.i
	for p.i < len(p.b) && (p.b[p.i] == ' ' || p.b[p.i] == '\n' || p.b[p.i] == '\r' || p.b[p.i] == '\t') {
		p.i++
	}
	if p.historyHash != nil && p.i > start {
		p.historyHash.Write(p.b[p.segment:start])
		p.segment = p.i
	}
}
func (p *formatParser) str() {
	p.i++
	start := p.i
	offset := bytes.IndexByte(p.b[start:], '"')
	if offset < 0 {
		p.i = len(p.b)
		p.bad = true
		return
	}
	quote := start + offset
	slash := quote
	for slash > start && p.b[slash-1] == '\\' {
		slash--
	}
	p.i = quote + 1
	if (quote-slash)%2 == 0 {
		return
	}
	// Dense escaped quotes are cheaper to scan directly after the first.
	for p.i < len(p.b) {
		c := p.b[p.i]
		p.i++
		if c == '\\' {
			p.i++
		} else if c == '"' {
			return
		}
	}
	p.bad = true
}

// value assumes json.Valid has already checked syntax. Object keys must be
// unescaped and unique; duplicate names and escaped names are ambiguous.
func (p *formatParser) value(depth int) {
	if depth > 128 {
		p.bad = true
		return
	}
	p.space()
	if p.i >= len(p.b) {
		p.bad = true
		return
	}
	switch p.b[p.i] {
	case '"':
		p.str()
	case '[', '{':
		obj := p.b[p.i] == '{'
		close := byte(']')
		if obj {
			close = '}'
		}
		p.i++
		var keys [8][2]int
		var seen map[string]struct{}
		n := 0
		for {
			p.space()
			if p.i >= len(p.b) {
				p.bad = true
				return
			}
			if p.b[p.i] == close {
				p.i++
				return
			}
			if n > 0 {
				p.i++
				p.space()
			}
			n++
			if obj {
				if n > 256 || p.b[p.i] != '"' {
					p.bad = true
					return
				}
				ks := p.i
				p.str()
				key := p.b[ks:p.i]
				if bytes.IndexByte(key, '\\') >= 0 {
					p.bad = true
					return
				}
				if n <= len(keys) {
					for _, span := range keys[:n-1] {
						if bytes.Equal(key, p.b[span[0]:span[1]]) {
							p.bad = true
							return
						}
					}
					keys[n-1] = [2]int{ks, p.i}
				} else {
					if seen == nil {
						seen = make(map[string]struct{}, len(keys)+1)
						for _, span := range keys {
							seen[string(p.b[span[0]:span[1]])] = struct{}{}
						}
					}
					if _, duplicate := seen[string(key)]; duplicate {
						p.bad = true
						return
					}
					seen[string(key)] = struct{}{}
				}
				p.space()
				p.i++
			}
			p.value(depth + 1)
			if p.bad {
				return
			}
		}
	default:
		for p.i < len(p.b) && !bytes.ContainsRune([]byte(",]} \r\n\t"), rune(p.b[p.i])) {
			p.i++
		}
	}
}

func normalized(h *formatHash, b []byte) {
	in, esc := false, false
	start := 0
	for i, c := range b {
		if in {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				in = false
			}
			continue
		}
		if c == '"' {
			in = true
		} else if c == ' ' || c == '\n' || c == '\r' || c == '\t' {
			h.Write(b[start:i])
			start = i + 1
		}
	}
	h.Write(b[start:])
}

var formatSeed = maphash.MakeSeed()

type formatHash struct{ a, b maphash.Hash }

func (h *formatHash) Write(p []byte)       { _, _ = h.a.Write(p); _, _ = h.b.Write(p) }
func (h *formatHash) WriteByte(c byte)     { h.a.WriteByte(c); h.b.WriteByte(c) }
func (h *formatHash) WriteString(s string) { h.a.WriteString(s); h.b.WriteString(s) }
func (h *formatHash) Sum() [2]uint64       { return [2]uint64{h.a.Sum64(), h.b.Sum64()} }
func newFormatHash() formatHash {
	var h formatHash
	h.a.SetSeed(prefixSeed)
	h.b.SetSeed(formatSeed)
	return h
}

// formatHistory extracts the requested prefix at the current array boundary.
// It never stores request contents or a per-item list.
func formatHistory(b []byte, end, want int) formatResult {
	var out formatResult
	if !json.Valid(b) || end <= 0 || end >= len(b) || b[end] != ']' {
		return out
	}
	p := formatParser{b: b}
	p.space()
	if p.i >= len(b) || b[p.i] != '{' {
		return out
	}
	p.i++
	env, sys, tools, params, hist := newFormatHash(), newFormatHash(), newFormatHash(), newFormatHash(), newFormatHash()
	fields := 0
	seenHistory := false
	seen := make(map[string]struct{})
	for {
		p.space()
		if p.i >= len(b) {
			return out
		}
		if b[p.i] == '}' {
			p.i++
			break
		}
		if fields > 0 {
			p.i++
			p.space()
		}
		fields++
		if fields > 256 || b[p.i] != '"' {
			return out
		}
		ks := p.i
		p.str()
		key := b[ks:p.i]
		if bytes.IndexByte(key, '\\') >= 0 {
			return out
		}
		if _, duplicate := seen[string(key)]; duplicate {
			return out
		}
		seen[string(key)] = struct{}{}
		p.space()
		p.i++
		p.space()
		vs := p.i
		isHist := bytes.Equal(key, []byte(`"input"`)) || bytes.Equal(key, []byte(`"messages"`))
		normalized(&env, key)
		env.WriteByte(':')
		if isHist {
			if seenHistory || p.i >= len(b) || b[p.i] != '[' {
				return out
			}
			seenHistory = true
			env.WriteString("[]")
			p.i++
			hist.WriteByte('[')
			p.space()
			if want == 0 {
				out.prefix = hist.Sum()
				out.cut = p.i
			}
			for p.i < end {
				if out.stamp.count > 0 {
					if b[p.i] != ',' {
						return out
					}
					hist.WriteByte(',')
					p.i++
					p.space()
				}
				p.historyHash, p.segment = &hist, p.i
				p.value(0)
				if p.bad || p.i > end {
					return out
				}
				hist.Write(b[p.segment:p.i])
				p.historyHash = nil
				out.stamp.count++
				if out.stamp.count == want {
					out.prefix = hist.Sum()
					out.cut = p.i
				}
				p.space()
			}
			if p.i != end {
				return out
			}
			p.i++
		} else {
			p.value(0)
			if p.bad {
				return out
			}
			normalized(&env, b[vs:p.i])
			h := &params
			if bytes.Equal(key, []byte(`"system"`)) || bytes.Equal(key, []byte(`"instructions"`)) {
				h = &sys
			} else if bytes.Equal(key, []byte(`"tools"`)) || bytes.Equal(key, []byte(`"tool_choice"`)) {
				h = &tools
			}
			normalized(h, key)
			h.WriteByte(':')
			normalized(h, b[vs:p.i])
			h.WriteByte(',')
		}
		env.WriteByte(',')
	}
	if !seenHistory {
		return out
	}
	out.stamp.prefix = hist.Sum()
	out.stamp.envelope = env.Sum()
	out.stamp.system = sys.Sum()
	out.stamp.tools = tools.Sum()
	out.stamp.params = params.Sum()
	out.stamp.valid = true
	out.valid = true
	return out
}
