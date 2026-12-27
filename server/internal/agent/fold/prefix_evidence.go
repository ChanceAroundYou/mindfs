package fold

import (
	"hash/maphash"
	"sort"
)

// A checkpoint represents an entire previously forwarded input/messages array,
// excluding its closing bracket. Keep only request-local offsets, two keyed
// fingerprints and upstream counters, never the request text or a session ID.
const RebuildSourceMeasuredPrefix = "measured_prefix"
const DelayRecentLoss = "recent-rebuild-loss"
const maxPrefixHistory = 32

var prefixSeed = maphash.MakeSeed()

type PrefixStamp struct {
	end             int
	history, footer uint64
	resetHistory    bool
}
type prefixObservation struct {
	PrefixStamp
	read int
}

// PrefixHistory is a bounded value snapshot copied under the proxy lock.
// Only the response owner can admit an observed, hot cache sample.
type PrefixHistory struct {
	samples [maxPrefixHistory]prefixObservation
	n       int
}

func (h *PrefixHistory) Observe(stamp PrefixStamp, read int) {
	if stamp.end <= 0 || read <= 0 {
		*h = PrefixHistory{}
		return
	}
	if stamp.resetHistory {
		h.n = 0
		stamp.resetHistory = false
	}
	for h.n > 0 && h.samples[h.n-1].end >= stamp.end {
		h.n--
	}
	if h.n == len(h.samples) {
		copy(h.samples[:], h.samples[1:])
		h.n--
	}
	h.samples[h.n] = prefixObservation{stamp, read}
	h.n++
}

// Match the bytes that would actually be forwarded, including all existing
// pointers. Walk once, taking hash snapshots at older input boundaries.
// A changed tool definition or setting after the array invalidates the match.
func matchPrefixes(b []byte, end int, changes []Replacement, history *PrefixHistory) (PrefixStamp, []prefixObservation) {
	if end <= 0 || end >= len(b) || b[end] != ']' {
		return PrefixStamp{}, nil
	}
	var hash maphash.Hash
	hash.SetSeed(prefixSeed)
	footer := maphash.Bytes(prefixSeed, b[end:])
	cursor, i := 0, 0
	var matches []prefixObservation
	for j := 0; j <= history.n; j++ {
		cut := end
		if j < history.n {
			old := history.samples[j]
			cut = old.end
			if cut > end || old.footer != footer || cut < cursor || (cut != end && b[cut] != ',') {
				continue
			}
		}
		for i < len(changes) && changes[i].Span.Start < cut {
			r := changes[i]
			if r.Span.Start < cursor || r.Span.End <= r.Span.Start || r.Span.End > end {
				return PrefixStamp{}, nil
			}
			hash.Write(b[cursor:r.Span.Start])
			hash.WriteString(r.Literal)
			cursor = r.Span.End
			i++
		}
		if cursor > cut {
			continue
		}
		hash.Write(b[cursor:cut])
		cursor = cut
		stamp := PrefixStamp{end: cut, history: hash.Sum64(), footer: footer}
		if j == history.n {
			if i != len(changes) {
				return PrefixStamp{}, nil
			}
			return stamp, matches
		}
		if stamp == history.samples[j].PrefixStamp {
			matches = append(matches, history.samples[j])
		}
	}
	return PrefixStamp{}, nil
}

func (p *rebuildProfile) bindPrefixes(body []byte, end int, sticky, first []Replacement, session *Session) PrefixStamp {
	if p == nil || end <= 0 || session == nil || p.unreliable != "" {
		return PrefixStamp{}
	}
	changes := make([]Replacement, 0, len(sticky)+len(first))
	changes = append(changes, sticky...)
	changes = append(changes, first...)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Span.Start < changes[j].Span.Start })
	stamp, matches := matchPrefixes(body, end, changes, &session.Prefixes)
	// Cache counters describe the immediately preceding request. Never
	// bridge a changed prompt or a switch back to an older branch.
	if h := &session.Prefixes; h.n > 0 && (len(matches) == 0 || matches[len(matches)-1] != h.samples[h.n-1]) {
		stamp.resetHistory = true
		return stamp
	}
	if len(matches) > 0 && session.CacheState == CacheHot && session.LastCacheRead > 0 && session.LastCacheRead <= session.LastContext {
		last := 0
		for _, b := range p.blocks {
			if b.Span.Start < last || !validProfileSpan(b.Span, len(body)) || b.Span.End > end {
				return PrefixStamp{}
			}
			last = b.Span.End
			if b.NonText {
				p.opaque = true
			}
		}
		if p.opaque {
			p.matched = matches
		}
	}
	return stamp
}

// Charge the entire last observed context beyond the matching historical
// read, including previously fresh input. Do not distribute opaque bytes or
// subtract speculative shrink. This is an estimate, not cache attribution.
func (p *rebuildProfile) measuredRebuild(earliest int, s *Session) (int, int, bool) {
	if len(p.matched) == 0 || s.CacheUnknown || s.CacheState != CacheHot {
		return 0, 0, false
	}
	i := sort.Search(len(p.blocks), func(i int) bool { return p.blocks[i].Span.End > earliest })
	if i < len(p.blocks) && p.blocks[i].Span.Start < earliest {
		return 0, 0, false
	}
	for j := len(p.matched) - 1; j >= 0; j-- {
		obs := p.matched[j]
		if obs.end > earliest || obs.read > s.LastContext {
			continue
		}
		prefix := min(s.LastCacheRead, obs.read)
		if prefix > 0 && prefix < s.LastContext {
			return s.LastContext - prefix, prefix, true
		}
	}
	return 0, 0, false
}

// Include positions to distinguish repeated copies of the same tool result.
// XOR keeps the fingerprint independent of render order (sticky first, new
// second). The splice verifier rejects overlapping spans before admission.
func historyID(replacements []Replacement) uint64 {
	var id uint64
	for _, r := range replacements {
		id ^= maphash.Comparable(prefixSeed, r)
	}
	return id
}
