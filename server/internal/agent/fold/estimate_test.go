package fold

import "testing"

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"short ascii rounds up", "abc", 1},
		{"exact four ascii bytes", "abcd", 1},
		{"eight ascii bytes", "abcdefgh", 2},
		{"cjk one token per rune", "中文工具输出", 6},
		{"mixed ascii and cjk", "abc中文", 1 + 2},
		{"newlines count as ascii", "a\nb\nc\nd", 2},
		{"invalid utf8 counts leading bytes", "\xff\xfe\x80", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateTokens(tc.text); got != tc.want {
				t.Fatalf("EstimateTokens(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

// Include malformed UTF-8 and multibyte characters straddling every word
// boundary. EstimateTokens retains the byte-at-a-time reference semantics.
func TestEstimateByteTokensMatchesStringAtEveryAlignment(t *testing.T) {
	data := []byte("ascii / 中文 / 🐚 / عربى\n")
	for i := range 256 {
		data = append(data, byte(i))
	}
	for start := range 8 {
		for end := start; end <= len(data); end++ {
			b := data[start:end]
			if got, want := EstimateByteTokens(b), EstimateTokens(string(b)); got != want {
				t.Fatalf("bytes[%d:%d]: got %d, want %d", start, end, got, want)
			}
		}
	}
}
