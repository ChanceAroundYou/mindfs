package fold

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func oldNormalized(h *formatHash, b []byte) {
	in, esc := false, false
	for _, c := range b {
		if in {
			h.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				in = false
			}
		} else if c == '"' {
			in = true
			h.WriteByte(c)
		} else if c != ' ' && c != '\n' && c != '\r' && c != '\t' {
			h.WriteByte(c)
		}
	}
}

func TestNormalizedMatchesByteReference(t *testing.T) {
	for _, s := range []string{
		` { "x" : "a b\\\" c\\\\d", "y" : [1, 2] } `,
		" \r\n\t", `" \\" tail"`, strings.Repeat(`{"long":"a b c"}`, 2048), strings.Repeat("x \t\r\ny", 2048),
	} {
		a, b := newFormatHash(), newFormatHash()
		normalized(&a, []byte(s))
		oldNormalized(&b, []byte(s))
		if a.Sum() != b.Sum() {
			t.Fatalf("different hashes for %q", s[:min(len(s), 80)])
		}
	}
}

func TestFormatHistoryKeyBoundaries(t *testing.T) {
	object := func(count, duplicate int) string {
		keys := make([]string, count)
		for i := range keys {
			n := i
			if i == count-1 && duplicate >= 0 {
				n = duplicate
			}
			keys[i] = fmt.Sprintf(`"k%d":%d`, n, i)
		}
		return "{" + strings.Join(keys, ",") + "}"
	}
	for _, tc := range []struct {
		item  string
		valid bool
	}{
		{object(8, -1), true}, {object(9, -1), true}, {object(9, 0), false}, {object(9, 7), false}, {object(256, -1), true}, {object(257, -1), false},
		{`{"a":1,"a":2}`, false}, {`{"\u0061":1}`, false}, {strings.Repeat("[", 128) + "0" + strings.Repeat("]", 128), true}, {strings.Repeat("[", 129) + "0" + strings.Repeat("]", 129), false}, {`{"a":`, false},
	} {
		body := []byte(`{"input":[` + tc.item + `]}`)
		result := formatHistory(body, len(body)-2, 1)
		if result.valid != tc.valid {
			t.Fatalf("item %.90s: valid=%v want %v", tc.item, result.valid, tc.valid)
		}
	}
}

func TestFormatHistoryPrefixCuts(t *testing.T) {
	body := []byte(`{"input":[ {"x":"a b"}, {"x":2}, {"x":3} ]}`)
	for _, tc := range []struct{ want, cut int }{{0, 11}, {1, 22}, {2, 31}, {3, 40}, {4, 0}} {
		p := formatHistory(body, len(body)-2, tc.want)
		if !p.valid || p.stamp.count != 3 || p.cut != tc.cut {
			t.Errorf("want %d: %+v", tc.want, p)
		}
	}
	empty := []byte(`{"input":[]}`)
	if p := formatHistory(empty, len(empty)-2, 0); !p.valid || p.stamp.count != 0 || p.cut != 10 {
		t.Fatalf("empty: %+v", p)
	}
}

// mapValue retains the former duplicate-key check for parser equivalence.
func mapValue(p *formatParser, depth int) {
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
		seen := make(map[string]struct{})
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
				start := p.i
				p.str()
				key := p.b[start:p.i]
				if bytes.IndexByte(key, '\\') >= 0 {
					p.bad = true
					return
				}
				if _, ok := seen[string(key)]; ok {
					p.bad = true
					return
				}
				seen[string(key)] = struct{}{}
				p.space()
				p.i++
			}
			mapValue(p, depth+1)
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

func TestFormatParserMatchesMapReference(t *testing.T) {
	for n := 0; n <= 257; n++ {
		keys := make([]string, n)
		for i := range keys {
			keys[i] = fmt.Sprintf(`"k%d":{"nested":[1,"a\\\" b"]}`, i)
		}
		for _, dup := range []bool{false, true} {
			if dup && n > 1 {
				keys[n-1] = keys[0]
			}
			body := []byte("{" + strings.Join(keys, ",") + "}")
			a, b := formatParser{b: body}, formatParser{b: body}
			a.value(0)
			mapValue(&b, 0)
			if a.bad != b.bad || a.i != b.i {
				t.Fatalf("n=%d dup=%v optimized=%+v reference=%+v", n, dup, a, b)
			}
		}
	}
}
