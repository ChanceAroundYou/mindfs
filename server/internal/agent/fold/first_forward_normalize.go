package fold

import (
	"strings"
	"unicode"
)

func logRepeated(text string, unique int) bool {
	lines := nonEmptyNormalizedLines(text)
	if len(lines) < 6 {
		return false
	}
	if unique <= 2 {
		return true
	}
	return unique*100 <= len(lines)*25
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
