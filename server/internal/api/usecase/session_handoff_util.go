package usecase

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

func handoffExchangeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "user"
	case "agent", "assistant":
		return "agent"
	case "":
		return "unknown"
	default:
		return strings.ToLower(strings.TrimSpace(role))
	}
}

func handoffRoleForSeq(roleBySeq map[int]string, seq int) string {
	if role := roleBySeq[seq]; role != "" {
		return role
	}
	return "unknown"
}

func handoffIsProhibition(text string) bool {
	lower := strings.ToLower(text)
	for _, kw := range []string{
		"禁止重跑", "不要重跑", "不得重跑", "禁止重新", "不要重新计算", "禁止重算", "禁止重复",
		"do not rerun", "don't rerun", "forbid rerun", "no rerun",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

var handoffSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{8,}`),
	regexp.MustCompile(`(?i)\b(caller[_-]?token|api[_-]?key|access[_-]?token|refresh[_-]?token|secret|password|token)\s*[:=]\s*\S+`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`),
}

// sanitizeHandoffText 去掉凭据样式的片段；私密推理块在选块阶段就不会进入交接包。
func sanitizeHandoffText(text string) string {
	out := text
	for _, re := range handoffSecretPatterns {
		out = re.ReplaceAllString(out, "[REDACTED]")
	}
	return out
}

func clipHandoffText(text string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit]) + " …[truncated]"
}

func handoffPathExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Stat(filepath.FromSlash(path))
	return err == nil
}

func handoffExistingSlashPath(path string) string {
	if !handoffPathExists(path) {
		return ""
	}
	return filepath.ToSlash(path)
}

func intText(v int) string { return int64Text(int64(v)) }

func int64Text(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

var errHandoffNilRuntime = errors.New("handoff runtime required")
