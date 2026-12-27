package fold

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func lc85Probe(body []byte, base HistoryPoint, disableFormat bool) HistoryProbe {
	p := HistoryProbe{Base: base, DisableFormat: disableFormat}
	end := len(body) - 2 // LC8.5 fixtures put the history array last.
	p.scan(body, &Conversation{HistoryEnd: end})
	p.verified(body, body, nil, nil, nil, -1)
	return p
}

func TestLC85HistoryReplayAppendWhitespace(t *testing.T) {
	// The wire keeps an already-issued pointer while the raw history contains
	// its archived source. The next request appends one item and changes only
	// JSON whitespace in the old prefix.
	rawBase := []byte(`{"input":[{"role":"user","content":"original"}]}`)
	wireBase := []byte(`{"input":[{"role":"user","content":"pointer"}]}`)
	base := HistoryProbe{}
	base.scan(rawBase, &Conversation{HistoryEnd: len(rawBase) - 2})
	start := strings.Index(string(rawBase), `"original"`)
	rewrite := Replacement{Span: Span{Start: start, End: start + len(`"original"`)}, Literal: `"pointer"`}
	base.verified(rawBase, wireBase, nil, nil, []Replacement{rewrite}, start)
	if base.Reason != "no_baseline" || !base.Current.Valid() {
		t.Fatalf("seed pointer: %+v", base)
	}

	raw := []byte(`{ "input" : [ { "role" : "user", "content" : "original" }, {"role":"user","content":"appended"} ]}`)
	wire := []byte(`{ "input" : [ { "role" : "user", "content" : "pointer" }, {"role":"user","content":"appended"} ]}`)
	start = strings.Index(string(raw), `"original"`)
	rewrite = Replacement{Span: Span{Start: start, End: start + len(`"original"`)}, Literal: `"pointer"`}
	for _, disabled := range []bool{false, true} {
		p := HistoryProbe{Base: base.Current, DisableFormat: disabled}
		p.scan(raw, &Conversation{HistoryEnd: len(raw) - 2})
		p.verified(raw, wire, []Replacement{rewrite}, nil, []Replacement{rewrite}, -1)
		if p.Reason != "history_changed" {
			t.Fatalf("disabled=%v lost strict replay or append: %+v", disabled, p)
		}
		if disabled {
			if p.CapacityMatch != "" || p.HistoryDetail != "" {
				t.Fatalf("disabled format diagnostic was computed: %+v", p)
			}
		} else if p.CapacityMatch != "whitespace" || p.HistoryDetail != "format_only" {
			t.Fatalf("whitespace append not diagnosed: %+v", p)
		}
	}

	// A content edit in the previously sent prefix must fail in both modes.
	changed := []byte(strings.Replace(string(raw), `"original"`, `"edited"`, 1))
	for _, disabled := range []bool{false, true} {
		p := lc85Probe(changed, base.Current, disabled)
		if p.Reason != "history_changed" || p.CapacityMatch != "" {
			t.Fatalf("disabled=%v accepted changed old item: %+v", disabled, p)
		}
	}
}

func lc85HistoryPair(size int, whitespace bool) ([]byte, []byte, []byte, Replacement) {
	content := strings.Repeat("x", 192)
	canonical := `{"role":"user","content":"` + content + `"}`
	formatted := ` { "role" : "user", "content" : "` + content + `" }`
	item := canonical
	if whitespace {
		item = formatted
	}
	var base strings.Builder
	base.Grow(size + 256)
	base.WriteString(`{"input":[`)
	for base.Len() < size-300 {
		if base.Len() > len(`{"input":[`) {
			base.WriteByte(',')
		}
		base.WriteString(canonical)
	}
	base.WriteString(`]}`)
	baseBody := []byte(base.String())
	baseEnd := len(baseBody) - 2
	baseCount := bytes.Count(baseBody, []byte(canonical))
	var next strings.Builder
	next.Grow(size + len(item) + 128)
	next.WriteString(`{"input":[`)
	for i := 0; i < baseCount; i++ {
		if i > 0 {
			next.WriteByte(',')
		}
		next.WriteString(item)
	}
	next.WriteString(`,{"role":"user","content":"tail"}]}`)
	nextBody := []byte(next.String())
	first := bytes.Index(baseBody[:baseEnd], []byte(`"content":"`))
	start := first + len(`"content":`)
	replay := Replacement{Span: Span{Start: start, End: start + len(`"`+content+`"`)}, Literal: `"pointer"`}
	return baseBody, nextBody, lc85ReplaceFirst(baseBody, []byte(`"`+content+`"`), []byte(`"pointer"`)), replay
}

func lc85ReplaceFirst(body, old, replacement []byte) []byte {
	start := bytes.Index(body, old)
	if start < 0 {
		return nil
	}
	out := make([]byte, 0, len(body)-len(old)+len(replacement))
	out = append(out, body[:start]...)
	out = append(out, replacement...)
	out = append(out, body[start+len(old):]...)
	return out
}

func BenchmarkLC85HistoryScanVerified(b *testing.B) {
	for _, size := range []int{1 << 20, 8 << 20, 32 << 20, 64 << 20} {
		name := fmt.Sprintf("%dMiB", size>>20)
		for _, whitespace := range []bool{false, true} {
			label := "append"
			if whitespace {
				label = "whitespace"
			}
			for _, disabled := range []bool{false, true} {
				mode := "format_on"
				if disabled {
					mode = "format_off"
				}
				b.Run(fmt.Sprintf("%s/%s/%s", name, label, mode), func(b *testing.B) {
					baseBody, body, wireBase, replay := lc85HistoryPair(size, whitespace)
					old := []byte(`"` + strings.Repeat("x", 192) + `"`)
					if bytes.Index(baseBody, old) < 0 {
						b.Fatal("missing replay source")
					}
					var seed HistoryProbe
					seed.scan(baseBody, &Conversation{HistoryEnd: len(baseBody) - 2})
					seed.verified(baseBody, wireBase, []Replacement{replay}, nil, []Replacement{replay}, -1)
					startNext := bytes.Index(body, old)
					if startNext < 0 {
						b.Fatal("missing next replay source")
					}
					replayNext := Replacement{Span: Span{Start: startNext, End: startNext + len(old)}, Literal: `"pointer"`}
					wireBody := lc85ReplaceFirst(body, old, []byte(`"pointer"`))
					b.ReportAllocs()
					b.SetBytes(int64(len(body)))
					b.ResetTimer()
					for range b.N {
						p := HistoryProbe{Base: seed.Current, DisableFormat: disabled}
						p.scan(body, &Conversation{HistoryEnd: len(body) - 2})
						p.verified(body, wireBody, []Replacement{replayNext}, nil, []Replacement{replayNext}, -1)
						if (whitespace && p.Reason != "history_changed") || (!whitespace && p.Reason != "ok") {
							b.Fatalf("bad probe: %+v", p)
						}
						if whitespace && !disabled && p.CapacityMatch != "whitespace" {
							b.Fatalf("format-on did not match whitespace: %+v", p)
						}
						if disabled && p.CapacityMatch != "" {
							b.Fatalf("format-off retained a match classification: %+v", p)
						}
					}
				})
			}
		}
	}
}
