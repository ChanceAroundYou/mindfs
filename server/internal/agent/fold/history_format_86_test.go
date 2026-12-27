package fold

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestHistoryItemsOnePassHashes(t *testing.T) {
	stringsToTest := []string{
		strings.Repeat("plain long string ", 4096),
		strings.Repeat("\\", 8192),
		strings.Repeat("\\\"x ", 4096),
		"tabs\tspaces  and newlines\n",
	}
	for _, text := range stringsToTest {
		encoded, _ := json.Marshal(text)
		items := []string{fmt.Sprintf(` { "text" : %s , "nested" : [ 1 , { "s" : "  " } ] } `, encoded), ` [ true , null , "  "] `, `42`}
		body := []byte(`{"input":[` + strings.Join(items, ", ") + `]}`)
		hist := newFormatHash()
		hist.WriteByte('[')
		expected := [][2]uint64{hist.Sum()}
		for i, item := range items {
			if i > 0 {
				hist.WriteByte(',')
			}
			normalized(&hist, []byte(strings.TrimSpace(item)))
			expected = append(expected, hist.Sum())
		}
		for want := 0; want <= len(items)+1; want++ {
			result := formatHistory(body, len(body)-2, want)
			if !result.valid || result.stamp.count != len(items) || result.stamp.prefix != expected[len(items)] {
				t.Fatalf("item hash mismatch want=%d", want)
			}
			if want <= len(items) && result.prefix != expected[want] {
				t.Fatalf("prefix hash mismatch want=%d", want)
			}
			if want > len(items) && (result.cut != 0 || result.prefix != [2]uint64{}) {
				t.Fatalf("out-of-range prefix: %+v", result)
			}
		}
	}
}

func TestHistoryStringQuoteParity(t *testing.T) {
	for n := 0; n <= 64; n++ {
		for _, suffix := range []string{"end", `\"escaped`, `\\\"more`} {
			text := strings.Repeat(`\`, n) + `"` + suffix
			encoded, _ := json.Marshal(text)
			body := []byte(`{"input":[` + string(encoded) + `]}`)
			result := formatHistory(body, len(body)-2, 1)
			if !result.valid || result.stamp.count != 1 {
				t.Fatalf("slashes=%d suffix=%q: %+v", n, suffix, result)
			}
			h := newFormatHash()
			h.WriteByte('[')
			normalized(&h, encoded)
			if result.stamp.prefix != h.Sum() {
				t.Fatalf("slashes=%d suffix=%q: digest mismatch", n, suffix)
			}
		}
	}
}
