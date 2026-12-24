package kanban

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

type routerReadResolveOptions struct {
	allowMissingFinal bool
	requireRegular    bool
	logOnly           bool
}

type routerReadPath struct {
	Abs  string
	Rel  string
	Info os.FileInfo
}

// resolvePath 把工具参数里的相对路径限制在授权根内：
//   - 拒绝绝对路径、盘符、反斜杠、NUL 与任何 ".." 组件；
//   - 拒绝 .git / .mindfs / .ssh 等目录与密钥、凭据、.env 类文件名；
//   - 逐组件 Lstat，任一路径组件是符号链接都拒绝；最后再用 EvalSymlinks 复核仍在根内。
func (t *routerReadTarget) resolvePath(rel string, opts routerReadResolveOptions) (routerReadPath, error) {
	var out routerReadPath
	raw := strings.TrimSpace(rel)
	if raw == "" {
		return out, errors.New("path required")
	}
	if strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") ||
		filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" {
		return out, ErrRouterReadOutOfRoot
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return out, ErrRouterReadOutOfRoot
		}
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return out, ErrRouterReadOutOfRoot
	}
	if routerReadSensitivePath(clean) {
		return out, ErrRouterReadSensitive
	}
	if opts.logOnly && !routerReadLogPath(clean) {
		return out, errors.New("router read log path must be a .log file or under logs/")
	}
	full := filepath.Join(t.root, filepath.FromSlash(clean))
	if !routerReadWithinRoot(t.root, full) {
		return out, ErrRouterReadOutOfRoot
	}
	parts := strings.Split(clean, "/")
	cur := t.root
	var finalInfo os.FileInfo
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && opts.allowMissingFinal && i == len(parts)-1 {
				return routerReadPath{Abs: cur, Rel: clean}, nil
			}
			return out, fmt.Errorf("resolve %s: %w", clean, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return out, ErrRouterReadSymlink
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return out, fmt.Errorf("resolve %s: path component is not a directory", clean)
			}
			continue
		}
		finalInfo = info
	}
	if opts.requireRegular && (finalInfo == nil || !finalInfo.Mode().IsRegular()) {
		return out, errors.New("router read path is not a regular file")
	}
	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return out, fmt.Errorf("resolve %s: %w", clean, err)
	}
	resolved = filepath.Clean(resolved)
	if !routerReadWithinRoot(t.root, resolved) {
		return out, ErrRouterReadOutOfRoot
	}
	return routerReadPath{Abs: resolved, Rel: clean, Info: finalInfo}, nil
}

func routerReadWithinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func routerReadSensitivePath(rel string) bool {
	for _, raw := range strings.Split(filepath.ToSlash(rel), "/") {
		part := strings.ToLower(strings.TrimSpace(raw))
		if part == "" {
			continue
		}
		switch part {
		case ".git", ".mindfs", ".ssh", ".aws", ".gnupg", ".kube", ".docker",
			"auth.json", ".netrc", ".git-credentials", ".npmrc", ".pypirc",
			"id_rsa", "id_ed25519", "known_hosts":
			return true
		}
		if strings.HasPrefix(part, ".env") || strings.HasPrefix(part, "id_rsa") ||
			strings.HasPrefix(part, "id_ed25519") || strings.HasPrefix(part, "credentials") ||
			strings.HasPrefix(part, "secret") || strings.Contains(part, "secrets") ||
			strings.Contains(part, "credentials") {
			return true
		}
		for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".keystore", ".kdbx", ".token"} {
			if strings.HasSuffix(part, suffix) {
				return true
			}
		}
	}
	return false
}

func routerReadLogPath(rel string) bool {
	lower := strings.ToLower(filepath.ToSlash(rel))
	base := filepath.Base(lower)
	if strings.HasSuffix(base, ".log") || strings.Contains(base, ".log.") {
		return true
	}
	for _, part := range strings.Split(lower, "/") {
		if part == "logs" {
			return true
		}
	}
	return false
}

var routerReadSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}\b`),
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}`),
	regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret|token|password|passwd|authorization)\b\s*[:=]\s*["']?[A-Za-z0-9_\-./+=]{12,}["']?`),
}

func redactRouterReadContent(text string) (string, bool) {
	out := text
	redacted := false
	for _, pattern := range routerReadSecretPatterns {
		if pattern.MatchString(out) {
			out = pattern.ReplaceAllString(out, "[REDACTED]")
			redacted = true
		}
	}
	return out, redacted
}

func truncateRouterReadContent(text string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

// decodeRouterReadText 拒绝 NUL 与非法 UTF-8；读片段截断在末尾时最多回退 3 个字节
// 丢掉被切开的半个 rune，日志尾部截断在开头时最多跳过 3 个续字节。
func decodeRouterReadText(data []byte, trimStart, trimEnd bool) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", ErrRouterReadBinary
	}
	if trimStart {
		for i := 0; i < 3 && len(data) > 0 && !utf8.RuneStart(data[0]); i++ {
			data = data[1:]
		}
	}
	if trimEnd {
		for i := 0; i < 3 && len(data) > 0 && !utf8.Valid(data); i++ {
			data = data[:len(data)-1]
		}
	}
	if !utf8.Valid(data) {
		return "", ErrRouterReadBinary
	}
	return string(data), nil
}
