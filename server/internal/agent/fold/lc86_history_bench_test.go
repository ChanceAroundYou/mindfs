package fold

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func lc86Seed(body []byte, disableFormat bool) HistoryProbe {
	seed := HistoryProbe{DisableFormat: disableFormat}
	seed.scan(body, &Conversation{HistoryEnd: len(body) - 2})
	return seed
}

func TestLC86HistoryScanOnlyAppendWhitespace(t *testing.T) {
	baseBody, appendBody, _, _ := lc85HistoryPair(1<<20, false)
	_, whitespaceBody, _, _ := lc85HistoryPair(1<<20, true)
	for _, tc := range []struct {
		name       string
		body       []byte
		whitespace bool
	}{
		{"append", appendBody, false},
		{"whitespace", whitespaceBody, true},
	} {
		for _, disabled := range []bool{false, true} {
			mode := "format_on"
			if disabled {
				mode = "format_off"
			}
			t.Run(fmt.Sprintf("%s/%s", tc.name, mode), func(t *testing.T) {
				seed := lc86Seed(baseBody, false)
				p := HistoryProbe{Base: seed.Current, DisableFormat: disabled}
				p.scan(tc.body, &Conversation{HistoryEnd: len(tc.body) - 2})
				if tc.whitespace {
					if p.Reason != "history_changed" {
						t.Fatalf("whitespace scan: %+v", p)
					}
					if disabled && p.Tail != 0 || !disabled && p.Tail <= 0 {
						t.Fatalf("whitespace tail with disabled=%v: %+v", disabled, p)
					}
					if disabled && (p.CapacityMatch != "" || p.HistoryDetail != "") {
						t.Fatalf("format-off classified whitespace: %+v", p)
					}
					if !disabled && (p.CapacityMatch != "whitespace" || p.HistoryDetail != "format_only") {
						t.Fatalf("format-on missed whitespace: %+v", p)
					}
				} else {
					if p.Reason != "ok" {
						t.Fatalf("strict append scan: %+v", p)
					}
					if disabled && (p.CapacityMatch != "" || p.HistoryDetail != "") {
						t.Fatalf("format-off classified strict append: %+v", p)
					}
					if !disabled && p.CapacityMatch != "strict" {
						t.Fatalf("format-on missed strict append: %+v", p)
					}
				}
			})
		}
	}
}

func lc86EscapedHistory() []byte {
	return []byte(`{"input":[{"role":"user","content":"` + strings.Repeat(`\\\"`, 1<<18) + `"}]}`)
}

func TestLC86HistoryDenseEscapesFixture(t *testing.T) {
	body := lc86EscapedHistory()
	if !json.Valid(body) {
		t.Fatal("dense escaped history is not valid JSON")
	}
	base := lc86Seed([]byte(`{"input":[{"role":"user","content":"seed"}]}`), false)
	p := HistoryProbe{Base: base.Current}
	p.scan(body, &Conversation{HistoryEnd: len(body) - 2})
	if p.Reason != "history_changed" {
		t.Fatalf("fixture should differ from seed: %+v", p)
	}
}

func BenchmarkLC86HistoryScanOnly(b *testing.B) {
	for _, size := range []int{1 << 20, 8 << 20} {
		for _, whitespace := range []bool{false, true} {
			caseName := "append"
			if whitespace {
				caseName = "whitespace"
			}
			for _, disabled := range []bool{false, true} {
				mode := "format_on"
				if disabled {
					mode = "format_off"
				}
				b.Run(fmt.Sprintf("%dMiB/%s/%s", size>>20, caseName, mode), func(b *testing.B) {
					baseBody, body, _, _ := lc85HistoryPair(size, whitespace)
					seed := lc86Seed(baseBody, false)
					probe := HistoryProbe{Base: seed.Current, DisableFormat: disabled}
					probe.scan(body, &Conversation{HistoryEnd: len(body) - 2})
					if whitespace && (!disabled && probe.CapacityMatch != "whitespace" || disabled && probe.CapacityMatch != "") {
						b.Fatalf("fixture classification mismatch: %+v", probe)
					}
					if !whitespace && probe.Reason != "ok" {
						b.Fatalf("strict append fixture mismatch: %+v", probe)
					}
					b.ReportAllocs()
					b.SetBytes(int64(len(body)))
					b.ResetTimer()
					for range b.N {
						p := HistoryProbe{Base: seed.Current, DisableFormat: disabled}
						p.scan(body, &Conversation{HistoryEnd: len(body) - 2})
					}
				})
			}
		}
	}
}

func BenchmarkLC86HistoryDenseEscapesScan(b *testing.B) {
	body := lc86EscapedHistory()
	base := lc86Seed([]byte(`{"input":[{"role":"user","content":"seed"}]}`), false)
	seed := base.Current
	check := HistoryProbe{Base: seed}
	check.scan(body, &Conversation{HistoryEnd: len(body) - 2})
	if !json.Valid(body) || check.Reason != "history_changed" {
		b.Fatal("dense escaped input fixture failed validation")
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for range b.N {
		p := HistoryProbe{Base: seed}
		p.scan(body, &Conversation{HistoryEnd: len(body) - 2})
	}
}
