package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"
)

func TestValidatedUniqueJSONDifferential(t *testing.T) {
	cases := []string{
		`{"a":1,"b":{"a":2},"c":[{"A":3},{"a":4}]}`,
		`{"a":1,"A":2}`, `{"a":1,"\u0061":2}`, `{"K":1,"k":2}`,
		`{"unknown":1e400}`, `{"unknown":1e300}`, `{"unknown":123456789012345678901234567890}`,
		`{"x":"escaped \" quote \\ end", "nested":[{},[],true,false,null,-0]}`,
		`{"x":[{"a":0,"A":1}]}`,
		strings.Repeat(`{"x":`, 35) + `0` + strings.Repeat(`}`, 35),
	}
	var fields []string
	for i := 0; i < 40; i++ {
		fields = append(fields, fmt.Sprintf(`"key%d":%d`, i, i))
	}
	cases = append(cases, `{`+strings.Join(fields, ",")+`}`, `{`+strings.Join(fields, ",")+`,"KEY39":0}`)
	rng := rand.New(rand.NewSource(20261227))
	keys := []string{`"alpha"`, `"ALPHA"`, `"beta"`, `"\u0061lpha"`, `"K"`, `"k"`}
	values := []string{`0`, `-123`, `1e400`, `1.5`, `"a\\\"b"`, `[{}, {"x":1}]`, `null`}
	for i := 0; i < 3000; i++ {
		var f []string
		for n := rng.Intn(8); n > 0; n-- {
			f = append(f, keys[rng.Intn(len(keys))]+":"+values[rng.Intn(len(values))])
		}
		cases = append(cases, `{"outer":[{`+strings.Join(f, ",")+`}]}`)
	}
	for _, input := range cases {
		if !json.Valid([]byte(input)) {
			t.Fatalf("bad fixture %s", input)
		}
		got, want := uniqueValidatedJSON([]byte(input)), uniqueJSON([]byte(input))
		if got != want {
			t.Fatalf("mismatch %s: got %v want %v", input, got, want)
		}
	}
}

func TestResponsesStreamUniqueBoundaries(t *testing.T) {
	terminal := `data: {"type":"response.completed","response":{"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":3},"output_tokens":2}}}` + "\n\n"
	tests := []struct {
		name, stream, class string
		err                 error
		withErr             bool
	}{
		{"valid", terminal, "complete", io.EOF, false},
		{"unknown overflow", `data: {"type":"response.completed","unknown":1e400,"response":{"usage":{"input_tokens":10}}}` + "\n\n", "malformed", io.EOF, false},
		{"duplicate unknown", `data: {"type":"response.completed","extra":[{"x":1,"X":2}],"response":{"usage":{"input_tokens":10}}}` + "\n\n", "malformed", io.EOF, false},
		{"escaped alias", `data: {"type":"response.completed","extra":{"x":1,"\u0078":2},"response":{"usage":{"input_tokens":10}}}` + "\n\n", "malformed", io.EOF, false},
		{"invalid syntax", `data: {"type":}` + "\n\n", "malformed", io.EOF, false},
		{"oversize", "data: " + strings.Repeat("a", defaultUsageLineLimit+1) + "\n\n", "oversize", io.EOF, false},
		{"failure", `data: {"type":"response.failed"}` + "\n\n", "upstream_failed", io.EOF, false},
		{"terminal conflict", terminal + terminal, "malformed", io.EOF, false},
		{"cancel after terminal", terminal, "complete_read_canceled", context.Canceled, false},
		{"cancel with data", terminal, "canceled", context.Canceled, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, chunk := range []int{1, 7, 4096} {
				s := newResponsesStream()
				for i := 0; i < len(tt.stream); i += chunk {
					end := min(i+chunk, len(tt.stream))
					_, _ = s.Write([]byte(tt.stream[i:end]))
				}
				class, u := s.result(tt.err, false, tt.withErr)
				if class != tt.class {
					t.Fatalf("chunk %d: %s", chunk, class)
				}
				if class == "complete" || class == "complete_read_canceled" {
					if !u.Seen || !u.seenContext || !u.seenRead || !u.seenOutput || u.seenWrite || u.InputTokens != 7 || u.CacheReadInputTokens != 3 || u.OutputTokens != 2 {
						t.Fatalf("totals: %+v", u)
					}
				}
			}
		})
	}
}
