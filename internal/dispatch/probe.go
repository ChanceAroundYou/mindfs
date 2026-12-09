package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	probeTimeout   = 10 * time.Second
	catalogTimeout = 20 * time.Second
)

func resolveBinary(env Env, overrideKey, name string) (string, error) {
	if override := strings.TrimSpace(env.Getenv(overrideKey)); override != "" {
		info, err := os.Stat(override)
		if err != nil {
			return "", err
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return "", fmt.Errorf("%s is not an executable file", override)
		}
		return override, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	return path, nil
}

func runProbe(ctx context.Context, env Env, path string, args []string, timeout time.Duration) RunResult {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return env.Runner.Run(probeCtx, RunSpec{Path: path, Args: args})
}

func firstNonEmptyLine(b []byte) string {
	for _, line := range strings.Split(string(b), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s
		}
	}
	return ""
}

// claudeCredentials checks the usual non-interactive credential sources. It
// returns only a source label, never a value.
func claudeCredentials(env Env) (string, bool) {
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.TrimSpace(env.Getenv(key)) != "" {
			return "env:" + key, true
		}
	}
	home, _ := env.HomeDir()
	var credentialPaths []string
	if dir := strings.TrimSpace(env.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		credentialPaths = append(credentialPaths, filepath.Join(dir, ".credentials.json"))
	}
	if home != "" {
		credentialPaths = append(credentialPaths, filepath.Join(home, ".claude", ".credentials.json"))
	}
	for _, path := range credentialPaths {
		if fileHasContent(path) {
			return "file:" + compactHomePath(path, home), true
		}
	}
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	if home != "" && settingsHasClaudeToken(settingsPath) {
		return "file:" + compactHomePath(settingsPath, home) + "#env.ANTHROPIC_*", true
	}
	return "", false
}

func codexCredentials(env Env) (string, bool) {
	if strings.TrimSpace(env.Getenv("OPENAI_API_KEY")) != "" {
		return "env:OPENAI_API_KEY", true
	}
	home, _ := env.HomeDir()
	dir := strings.TrimSpace(env.Getenv("CODEX_HOME"))
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".codex")
	}
	if dir != "" {
		path := filepath.Join(dir, "auth.json")
		if fileHasContent(path) {
			return "file:" + compactHomePath(path, home), true
		}
	}
	return "", false
}

func fileHasContent(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 2
}

func settingsHasClaudeToken(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	// Windows tools commonly write UTF-8 with a BOM; json.Unmarshal rejects it.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if json.Unmarshal(data, &settings) != nil {
		return false
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.TrimSpace(settings.Env[key]) != "" {
			return true
		}
	}
	return false
}

func compactHomePath(path, home string) string {
	clean := filepath.Clean(path)
	if home == "" {
		return clean
	}
	home = filepath.Clean(home)
	if clean == home {
		return "~"
	}
	if strings.HasPrefix(clean, home+string(filepath.Separator)) {
		return "~" + strings.TrimPrefix(clean, home)
	}
	return clean
}

type httpResult struct {
	Status int
	Body   []byte
}

func httpGet(ctx context.Context, env Env, url string, headers map[string]string, timeout time.Duration) (httpResult, error) {
	return httpDo(ctx, env, http.MethodGet, url, nil, headers, timeout)
}

func httpPost(ctx context.Context, env Env, url string, body any, headers map[string]string, timeout time.Duration) (httpResult, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return httpResult{}, err
	}
	return httpDo(ctx, env, http.MethodPost, url, payload, headers, timeout)
}

func httpDo(ctx context.Context, env Env, method, url string, body []byte, headers map[string]string, timeout time.Duration) (httpResult, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, url, reader)
	if err != nil {
		return httpResult{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		if value != "" {
			req.Header.Set(key, value)
		}
	}
	resp, err := env.HTTPClient.Do(req)
	if err != nil {
		return httpResult{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return httpResult{}, err
	}
	return httpResult{Status: resp.StatusCode, Body: data}, nil
}

func decodeJSON(b []byte, out any) error {
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	return nil
}

// formatArgv renders an argv for the receipt. Prompts are never included; the
// receipt carries the prompt SHA-256 instead.
func formatArgv(bin string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteArg(bin))
	for _, arg := range args {
		parts = append(parts, quoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func quoteArg(arg string) string {
	if arg == "" || strings.ContainsAny(arg, " \t\n\"'") {
		return fmt.Sprintf("%q", arg)
	}
	return arg
}
