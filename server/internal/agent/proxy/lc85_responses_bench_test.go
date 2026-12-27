package proxy

import (
	"io"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold/responses"
)

func lc85SSEFixture(padding int) []byte {
	return []byte("event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"a\"}\r\n\r\nevent: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"b\"}\r\n\r\nevent: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":300,\"cache_write_tokens\":100},\"output_tokens\":27},\"fixture_padding\":\"" + strings.Repeat("p", padding) + "\"}}\r\n\r\n")
}

func lc85ScanPrior(stream []byte, chunk int) (bool, usageTotals) {
	usage := responses.NewUsageScanner()
	evidence := newUsageScanner()
	for start := 0; start < len(stream); start += chunk {
		end := start + chunk
		if end > len(stream) {
			end = len(stream)
		}
		part := stream[start:end]
		_, _ = usage.Write(part)
		_, _ = evidence.Write(part)
	}
	oldUsage, seen := usage.Totals().Usage()
	totals := foldUsageTotals(oldUsage)
	raw := evidence.Totals()
	if raw.Seen {
		totals = totals.withPresence(raw.seenRead, raw.seenWrite, raw.seenContext)
	}
	if !seen {
		totals = usageTotals{}
	}
	return evidence.streamInterrupted(nil, nil), totals
}

func lc85ScanCurrent(stream []byte, chunk int) (string, usageTotals) {
	now := newResponsesStream()
	for start := 0; start < len(stream); start += chunk {
		end := start + chunk
		if end > len(stream) {
			end = len(stream)
		}
		_, _ = now.Write(stream[start:end])
	}
	outcome, totals := now.result(io.EOF, false, false)
	return outcome, totals
}

func TestLC85ResponsesDualScannerFragmentsAndLargeEvent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		padding int
		chunk   int
	}{
		{"byte_fragments", 0, 1},
		{"irregular_fragments", 0, 37},
		{"large_event_fragments", 256 << 10, 4093},
		{"large_event_single_write", 256 << 10, 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := lc85SSEFixture(tc.padding)
			outcome, current := lc85ScanCurrent(stream, tc.chunk)
			interrupted, old := lc85ScanPrior(stream, tc.chunk)
			if outcome != "complete" || interrupted {
				t.Fatalf("termination current=%q old_interrupted=%v", outcome, interrupted)
			}
			if !old.Seen || old.ContextTokens() != 1000 || old.InputTokens != 600 || old.CacheReadInputTokens != 300 || old.CacheCreationInputTokens != 100 || old.OutputTokens != 27 || !old.seenContext || !old.seenRead || !old.seenWrite {
				t.Fatalf("old scanner counters/presence: %+v", old)
			}
			if !current.Seen || current.ContextTokens() != old.ContextTokens() || current.InputTokens != old.InputTokens || current.CacheReadInputTokens != old.CacheReadInputTokens || current.CacheCreationInputTokens != old.CacheCreationInputTokens || current.OutputTokens != old.OutputTokens || current.seenContext != old.seenContext || current.seenRead != old.seenRead || current.seenWrite != old.seenWrite {
				t.Fatalf("old/current mismatch: old=%+v current=%+v", old, current)
			}
		})
	}
}

func BenchmarkLC85ResponsesDualScan(b *testing.B) {
	for _, tc := range []struct {
		name    string
		padding int
		chunk   int
	}{
		{"small/chunk1", 0, 1},
		{"small/chunk4096", 0, 4096},
		{"large256KiB/chunk4096", 256 << 10, 4096},
	} {
		stream := lc85SSEFixture(tc.padding)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(stream)))
			b.ResetTimer()
			for _, path := range []string{"old_dual", "current"} {
				b.Run(path, func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(len(stream)))
					b.ResetTimer()
					for range b.N {
						if path == "old_dual" {
							interrupted, totals := lc85ScanPrior(stream, tc.chunk)
							if interrupted || !totals.Seen || totals.ContextTokens() != 1000 {
								b.Fatalf("old path mismatch: %+v", totals)
							}
						} else {
							outcome, totals := lc85ScanCurrent(stream, tc.chunk)
							if outcome != "complete" || !totals.Seen || totals.ContextTokens() != 1000 {
								b.Fatalf("current path mismatch: %s %+v", outcome, totals)
							}
						}
					}
				})
			}
		})
	}
}

func TestLC85ResponsesCounterFixtureIsExplicit(t *testing.T) {
	// Keep the shared scan fixture explicit about write and output fields so
	// this comparison measures implementation work rather than presence policy.
	stream := string(lc85SSEFixture(0))
	for _, field := range []string{`"cache_write_tokens":100`, `"output_tokens":27`} {
		if !strings.Contains(stream, field) {
			t.Fatalf("missing comparison field %s", field)
		}
	}
	if !strings.Contains(stream, `"input_tokens":1000`) {
		t.Fatal("missing total input")
	}
}
