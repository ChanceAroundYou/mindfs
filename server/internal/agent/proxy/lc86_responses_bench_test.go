package proxy

import (
	"fmt"
	"strings"
	"testing"
)

const lc86DeltaFrames = 256

func lc86SSEFixture(escaped bool) []byte {
	delta := `plain delta text`
	if escaped {
		delta = `escaped quote: \"; slash: \\; newline: \n`
	}
	var stream strings.Builder
	stream.Grow(lc86DeltaFrames*128 + 256)
	for range lc86DeltaFrames {
		stream.WriteString("event: response.output_text.delta\r\n")
		stream.WriteString(`data: {"type":"response.output_text.delta","delta":"`)
		stream.WriteString(delta)
		stream.WriteString(`"}` + "\r\n\r\n")
	}
	stream.WriteString("event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":300,\"cache_write_tokens\":100},\"output_tokens\":27}}}\r\n\r\n")
	return []byte(stream.String())
}

func TestLC86ResponsesDeltaFramesAndEscapes(t *testing.T) {
	for _, escaped := range []bool{false, true} {
		name := "plain"
		if escaped {
			name = "escaped"
		}
		stream := lc86SSEFixture(escaped)
		if got := strings.Count(string(stream), "event: response.output_text.delta"); got != lc86DeltaFrames {
			t.Fatalf("%s delta frame count=%d", name, got)
		}
		for _, chunk := range []int{1, 37, 4096} {
			t.Run(fmt.Sprintf("%s/chunk%d", name, chunk), func(t *testing.T) {
				outcome, current := lc85ScanCurrent(stream, chunk)
				interrupted, old := lc85ScanPrior(stream, chunk)
				if outcome != "complete" || interrupted {
					t.Fatalf("terminal mismatch current=%s old_interrupted=%v", outcome, interrupted)
				}
				if !current.Seen || !old.Seen || current.ContextTokens() != 1000 || old.ContextTokens() != 1000 || current.InputTokens != 600 || old.InputTokens != 600 || current.CacheReadInputTokens != 300 || old.CacheReadInputTokens != 300 || current.CacheCreationInputTokens != 100 || old.CacheCreationInputTokens != 100 || current.OutputTokens != 27 || old.OutputTokens != 27 {
					t.Fatalf("counter mismatch old=%+v current=%+v", old, current)
				}
				if current.seenContext != old.seenContext || current.seenRead != old.seenRead || current.seenWrite != old.seenWrite {
					t.Fatalf("presence mismatch old=%+v current=%+v", old, current)
				}
			})
		}
	}
}

func BenchmarkLC86ResponsesDeltaFrames(b *testing.B) {
	for _, escaped := range []bool{false, true} {
		caseName := "plain"
		if escaped {
			caseName = "escaped"
		}
		stream := lc86SSEFixture(escaped)
		if got := strings.Count(string(stream), "event: response.output_text.delta"); got != lc86DeltaFrames {
			b.Fatalf("fixture has %d delta frames", got)
		}
		for _, chunk := range []int{37, 4096} {
			b.Run(fmt.Sprintf("%s/chunk%d", caseName, chunk), func(b *testing.B) {
				// Validate both paths before starting the timer. The timed iterations
				// use identical bytes, write boundaries, and a fixed terminal event.
				outcome, current := lc85ScanCurrent(stream, chunk)
				interrupted, old := lc85ScanPrior(stream, chunk)
				if outcome != "complete" || interrupted || !current.Seen || !old.Seen || current.ContextTokens() != old.ContextTokens() || current.OutputTokens != old.OutputTokens {
					b.Fatalf("fixture scan mismatch old=%+v current=%+v", old, current)
				}
				for _, path := range []string{"old_dual", "current"} {
					b.Run(path, func(b *testing.B) {
						b.ReportAllocs()
						b.SetBytes(int64(len(stream)))
						b.ResetTimer()
						for range b.N {
							if path == "old_dual" {
								interrupted, totals := lc85ScanPrior(stream, chunk)
								if interrupted || !totals.Seen || totals.ContextTokens() != 1000 {
									b.Fatalf("old scan mismatch: %+v", totals)
								}
							} else {
								outcome, totals := lc85ScanCurrent(stream, chunk)
								if outcome != "complete" || !totals.Seen || totals.ContextTokens() != 1000 {
									b.Fatalf("current scan mismatch: %s %+v", outcome, totals)
								}
							}
						}
					})
				}
			})
		}
	}
}
