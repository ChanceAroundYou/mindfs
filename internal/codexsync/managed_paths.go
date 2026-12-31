package codexsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func walkManaged(root string, visit func(name, full string, info os.FileInfo) error) error {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("managed root must be a real directory")
	}
	return filepath.WalkDir(root, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == root {
			return nil
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if excludedManagedPath(name) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("managed path %q is a symlink", name)
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return visit(name, full, info)
	})
}

func managedFilePath(p Paths, name string) (string, string, error) {
	if strings.TrimSpace(p.AgentsRoot) == "" {
		return "", "", errors.New("managed agents root is empty")
	}
	clean := path.Clean(name)
	if name == "" || clean != name || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(name) || strings.Contains(name, `\`) {
		return "", "", fmt.Errorf("invalid managed relative path %q", name)
	}
	return filepath.Join(p.AgentsRoot, filepath.FromSlash(clean)), clean, nil
}

func managedPathAllowed(name string) bool {
	if excludedManagedPath(name) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) == 1 {
		switch parts[0] {
		case "AGENTS.md", "HARNESSES.md", "MANAGED_ASSETS.md", "README.md":
			return true
		}
		return false
	}
	switch parts[0] {
	case "skills", "scripts", "mcp":
		return true
	case "codex":
		if len(parts) == 2 {
			switch parts[1] {
			case "AGENTS.md", "README.md", "config.toml", "env.yml", "hooks.json", "providers.json":
				return true
			}
		}
		if len(parts) == 3 && parts[1] == "profiles" && parts[2] == "llmux.config.toml" {
			return true
		}
		if len(parts) >= 3 {
			switch parts[1] {
			case "assets", "docs", "references", "scripts", "skills":
				return !(parts[1] == "scripts" && parts[len(parts)-1] == "sync-codex.sh")
			}
		}
		return false
	case "claude":
		if len(parts) == 2 {
			switch parts[1] {
			case "CLAUDE.md", "README.md", "bash-env.sh", "env.yml", "mcp.shared.json", "settings.shared.json":
				return true
			}
		}
		if len(parts) >= 3 {
			switch parts[1] {
			case "config", "git-hooks", "hooks", "rules", "scripts", "skills", "tests", "workflows":
				return true
			}
		}
		return false
	case "dsh", "hermes":
		return len(parts) >= 2 && (parts[1] == "AGENTS.md" || parts[1] == "README.md" || parts[1] == "env.yml" || parts[1] == "scripts" || parts[1] == "skills")
	default:
		return false
	}
}

func excludedManagedPath(name string) bool {
	parts := strings.Split(strings.ToLower(name), "/")
	for _, part := range parts {
		if part == ".git" || part == ".archive" || part == ".render" || part == ".claude" || part == ".pre-merge-backups" || part == "node_modules" || part == "__pycache__" || part == "cache" || part == "caches" || part == "backup" || part == "backups" {
			return true
		}
		if strings.HasPrefix(part, ".env") || strings.HasSuffix(part, ".bak") || strings.Contains(part, ".bak-") || strings.HasSuffix(part, ".tmp") || strings.HasSuffix(part, ".lock") {
			return true
		}
		if part == ".hostpath-allowlist" || part == "local-secrets" || part == "credentials" || part == "secrets" || part == "private-keys" || part == "auth.json" || strings.HasPrefix(part, "settings.local") || strings.Contains(part, ".local.") {
			return true
		}
		if part == "skills-sync.sh" || part == "skills-bootstrap.sh" || part == "render-agents.py" || part == "render-all.py" || part == "render-skill.py" || part == "skill-farm.py" || part == "skill-policy.py" || part == "skills-audit.py" || part == "skills-session-start.py" {
			return true
		}
	}
	return false
}

var (
	privateKeyBlock          = []byte("-----BEGIN ")
	credentialAssignment     = regexp.MustCompile(`(?im)^\s*["']?(api[_-]?key|access[_-]?token|refresh[_-]?token|password|client[_-]?secret|private[_-]?key)["']?\s*[:=]\s*["']?[^"'\s,}#]{8,}`)
	yamlCredentialAssignment = regexp.MustCompile(`(?im)^\s*(api[_-]?key|access[_-]?token|refresh[_-]?token|password|client[_-]?secret|private[_-]?key)\s*:\s*["']?[^"'\s,}#]{8,}`)
)

func sensitiveContent(name string, b []byte) bool {
	if bytes.Contains(b, privateKeyBlock) {
		return true
	}
	if filepath.Ext(name) == ".yml" || filepath.Ext(name) == ".yaml" {
		for _, match := range yamlCredentialAssignment.FindAll(b, -1) {
			if looksLikeLiteralCredential(match) {
				return true
			}
		}
	}
	for _, match := range credentialAssignment.FindAll(b, -1) {
		if looksLikeLiteralCredential(match) {
			return true
		}
	}
	return false
}

func looksLikeLiteralCredential(match []byte) bool {
	text := strings.TrimSpace(string(match))
	for _, sep := range []string{":", "="} {
		if index := strings.Index(text, sep); index >= 0 {
			text = strings.TrimSpace(text[index+1:])
			break
		}
	}
	text = strings.Trim(text, `"'`)
	if text == "" || strings.HasPrefix(text, "$") || strings.HasPrefix(text, "<") || strings.Contains(text, "getenv(") || strings.Contains(text, "process.env") {
		return false
	}
	lower := strings.ToLower(text)
	for _, placeholder := range []string{"example", "changeme", "your_", "replace_", "placeholder", "redacted", "dummy", "test-token"} {
		if strings.Contains(lower, placeholder) {
			return false
		}
	}
	if strings.Contains(text, "sk-") || strings.Contains(text, "ghp_") || strings.Contains(text, "github_pat_") || strings.Contains(text, "xox") || strings.Contains(text, "AKIA") {
		return len(text) >= 16
	}
	if len(text) < 8 || strings.ContainsAny(text, " \t(){}") {
		return false
	}
	classes := 0
	var lowerSeen, upperSeen, digitSeen, symbolSeen bool
	for _, ch := range text {
		switch {
		case ch >= 'a' && ch <= 'z':
			lowerSeen = true
		case ch >= 'A' && ch <= 'Z':
			upperSeen = true
		case ch >= '0' && ch <= '9':
			digitSeen = true
		default:
			symbolSeen = true
		}
	}
	for _, seen := range []bool{lowerSeen, upperSeen, digitSeen, symbolSeen} {
		if seen {
			classes++
		}
	}
	return classes >= 2 || len(text) >= 24
}

func validateManagedContent(name string, payload []byte) error {
	switch name {
	case "codex/config.toml":
		if err := ValidateSharedProfile("default", payload); err != nil {
			return fmt.Errorf("validate managed Codex default profile: %w", err)
		}
	case "codex/profiles/llmux.config.toml":
		if err := ValidateSharedProfile("llmux", payload); err != nil {
			return fmt.Errorf("validate managed Codex llmux profile: %w", err)
		}
	case "codex/providers.json":
		if err := ValidateProviderMetadata(payload); err != nil {
			return fmt.Errorf("validate managed provider metadata: %w", err)
		}
	case "claude/settings.shared.json", "claude/mcp.shared.json":
		var value any
		if err := json.Unmarshal(payload, &value); err != nil {
			return fmt.Errorf("validate managed Claude JSON: %w", err)
		}
		if err := rejectClaudeSecrets(name, value, ""); err != nil {
			return err
		}
		if err := rejectClaudeLiteralTokens(name, value); err != nil {
			return err
		}
	default:
		if filepath.Ext(name) == ".json" {
			var value any
			if err := json.Unmarshal(payload, &value); err == nil {
				if err := rejectClaudeSecrets(name, value, ""); err != nil {
					return err
				}
				if err := rejectClaudeLiteralTokens(name, value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func readRegularOptional(full string) ([]byte, error) {
	info, err := os.Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("managed destination %q is not a regular file", full)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func rejectSymlinkParents(root, name string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("managed root must be a real directory")
	}
	current := root
	parts := strings.Split(name, "/")
	for i, part := range parts {
		current = filepath.Join(current, filepath.FromSlash(part))
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("managed path %q contains a symlink", name)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("managed parent of %q is not a directory", name)
		}
	}
	return nil
}

func backupManaged(stateDir, name string, payload []byte) error {
	dst, err := backupPath(stateDir, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(dst, payload, 0o600)
}

func backupPath(stateDir, name string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("managed state directory is empty")
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	return filepath.Join(stateDir, "managed-backups", filepath.FromSlash(name)+"."+stamp+".bak"), nil
}
