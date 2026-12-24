package fold

import (
	"crypto/sha256"
	"strings"
	"unicode"
)

func logRepeated(text string) bool {
	rawLines := nonEmptyRawLines(text)
	lines := nonEmptyNormalizedLines(text)
	if len(lines) < 6 {
		return false
	}
	seen := make(map[string]int)
	structured := 0
	repeats := 0
	for index, line := range lines {
		if logLineStructured(rawLines[index]) {
			structured++
		}
		seen[line]++
		if seen[line] >= 2 {
			repeats++
		}
	}
	if len(seen) <= 2 {
		return true
	}
	return structured*2 >= len(lines) && repeats*2 >= len(lines) && len(seen)*100 <= len(lines)*40
}

func nonEmptyRawLines(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func logLineStructured(line string) bool {
	if line == "" {
		return false
	}
	if stripLeadingTimestamp(line) != line {
		return true
	}
	lower := strings.ToLower(line)
	for _, marker := range []string{"level=", "error:", "warn:", "info:", "debug:", "trace:", "status=", "path="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return strings.Count(line, "=") >= 2 || strings.Count(line, ":") >= 2
}

// repeatedContentSections counts consecutive equal multi-line blocks in
// otherwise unstructured text. A duplicate four-line window supplies a
// candidate period; the candidate is then verified line by line. The repeated
// run must cover at least half of the non-empty lines so a few coincidental
// duplicates never make an unfamiliar document eligible.
func repeatedContentSections(text string) int {
	lines := nonEmptyRawLines(text)
	if len(lines) < 8 {
		return 0
	}
	type candidate struct {
		start  int
		period int
	}
	const window = 4
	first := make(map[[32]byte]int)
	seen := make(map[candidate]struct{})
	for index := 0; index+window <= len(lines); index++ {
		digest := firstForwardWindowDigest(lines[index : index+window])
		start, ok := first[digest]
		if !ok {
			first[digest] = index
			continue
		}
		period := index - start
		if period < window || start+2*period > len(lines) {
			continue
		}
		key := candidate{start: start, period: period}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		runs := 1
		for start+(runs+1)*period <= len(lines) &&
			firstForwardLineRangeEqual(lines, start, start+runs*period, period) {
			runs++
		}
		if runs >= 2 && runs*period*2 >= len(lines) {
			return runs
		}
	}
	return 0
}

func firstForwardWindowDigest(lines []string) [32]byte {
	hasher := sha256.New()
	for _, line := range lines {
		_, _ = hasher.Write([]byte(line))
		_, _ = hasher.Write([]byte{'\n'})
	}
	var out [32]byte
	copy(out[:], hasher.Sum(nil))
	return out
}

func firstForwardLineRangeEqual(lines []string, first, second, width int) bool {
	for offset := 0; offset < width; offset++ {
		if lines[first+offset] != lines[second+offset] {
			return false
		}
	}
	return true
}

func nonEmptyNormalizedLines(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, normalizeLogLine(line))
	}
	return out
}

func uniqueNormalizedLines(text string) int {
	seen := make(map[string]struct{})
	for _, line := range nonEmptyNormalizedLines(text) {
		seen[line] = struct{}{}
	}
	return len(seen)
}

// normalizeLogLine removes volatile prefixes/values that make repeated log
// lines look distinct, without erasing numbered payload lines (a file listing
// with incrementing line numbers must stay distinct).
func normalizeLogLine(line string) string {
	line = strings.TrimSpace(line)
	line = stripLeadingTimestamp(line)
	line = replaceHexToken(line)
	line = replaceISCALEDuration(line)
	line = replaceLongHexID(line)
	return line
}

func stripLeadingTimestamp(line string) string {
	candidates := []string{"[", "("}
	for _, open := range candidates {
		if strings.HasPrefix(line, open) {
			if close := strings.IndexByte(line, ']'); open == "[" && close > 0 && close < 40 {
				inside := line[1:close]
				if looksLikeTimestamp(inside) {
					return strings.TrimSpace(line[close+1:])
				}
			}
		}
	}
	fields := strings.Fields(line)
	if len(fields) >= 2 && looksLikeTimestamp(fields[0]) {
		return strings.Join(fields[1:], " ")
	}
	return line
}

func looksLikeTimestamp(value string) bool {
	value = strings.Trim(value, "[]")
	if len(value) < 8 {
		return false
	}
	digits := 0
	colons := 0
	dashes := 0
	for _, r := range value {
		switch {
		case unicode.IsDigit(r):
			digits++
		case r == ':':
			colons++
		case r == '-':
			dashes++
		case r == 'T' || r == 'Z' || r == '.' || r == '+' || r == ' ':
		default:
			return false
		}
	}
	return digits >= 6 && (colons >= 1 || dashes >= 2)
}

func replaceHexToken(line string) string {
	var builder strings.Builder
	changed := false
	for i := 0; i < len(line); {
		if i+2 <= len(line) && line[i] == '0' && (line[i+1] == 'x' || line[i+1] == 'X') {
			j := i + 2
			for j < len(line) && isHexDigit(line[j]) {
				j++
			}
			if j > i+2 {
				builder.WriteString("0x…")
				i = j
				changed = true
				continue
			}
		}
		builder.WriteByte(line[i])
		i++
	}
	if !changed {
		return line
	}
	return builder.String()
}

func replaceLongHexID(line string) string {
	var builder strings.Builder
	changed := false
	for i := 0; i < len(line); {
		if isHexDigit(line[i]) {
			j := i
			for j < len(line) && (isHexDigit(line[j]) || line[j] == '-') {
				j++
			}
			token := line[i:j]
			hexCount := 0
			for k := 0; k < len(token); k++ {
				if isHexDigit(token[k]) {
					hexCount++
				}
			}
			if hexCount >= 12 && (strings.Contains(token, "-") || containsHexLetter(token)) {
				builder.WriteString("…")
				i = j
				changed = true
				continue
			}
		}
		builder.WriteByte(line[i])
		i++
	}
	if !changed {
		return line
	}
	return builder.String()
}

func replaceISCALEDuration(line string) string {
	var builder strings.Builder
	changed := false
	for i := 0; i < len(line); {
		if unicode.IsDigit(rune(line[i])) && (i == 0 || !isWordChar(line[i-1])) {
			j := i
			for j < len(line) && (unicode.IsDigit(rune(line[j])) || line[j] == '.') {
				j++
			}
			k := j
			for k < len(line) && unicode.IsLetter(rune(line[k])) {
				k++
			}
			unit := line[j:k]
			switch unit {
			case "ns", "us", "µs", "ms", "s", "m", "h":
				builder.WriteString("…" + unit)
				i = k
				changed = true
				continue
			}
		}
		builder.WriteByte(line[i])
		i++
	}
	if !changed {
		return line
	}
	return builder.String()
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func containsHexLetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'a' && s[i] <= 'f') || (s[i] >= 'A' && s[i] <= 'F') {
			return true
		}
	}
	return false
}

func isWordChar(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func countLines(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		lines++
	}
	return lines
}
